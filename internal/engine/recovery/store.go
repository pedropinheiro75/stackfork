//go:build linux || darwin

// Package recovery records the intent of the disposable guest's supervisor.
// Only the supervisor may write the private directory. Records never contain
// process IDs, credentials, command lines or host paths.
package recovery

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
)

type Phase uint8

const (
	Stopped Phase = iota + 1
	Starting
	Ready
	Sleeping
)

// A volume has one permanent owner. Project is a stable, opaque identity.
type Key struct {
	Project [32]byte
	Volume  uint32
}

type Record struct {
	Key
	Generation uint64
	Phase      Phase
}

var (
	ErrNotSleeping = errors.New("guest project is not sleeping")
	ErrStale       = errors.New("stale guest launch")
	ErrInvalid     = errors.New("invalid guest recovery state")
)

func (k Key) valid() bool { return k.Volume != 0 && k.Project != [32]byte{} }

type Store struct {
	mu  sync.Mutex
	dir *os.File
}

// Open acquires the sole writer lock. The directory must already exist,
// remain at the same path and be private to the supervisor.
func Open(path string) (*Store, error) {
	return open(path, true)
}

// OpenCommitted refuses an interrupted update without discarding it.
// A replacement owner cannot tell whether a pending write was a stop.
func OpenCommitted(path string) (*Store, error) {
	return open(path, false)
}

func open(path string, discard bool) (*Store, error) {
	if !filepath.IsAbs(path) {
		return nil, ErrInvalid
	}
	fd, err := syscall.Open(path, syscall.O_DIRECTORY|syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	dir := os.NewFile(uintptr(fd), path)
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		dir.Close()
		return nil, err
	}
	info, err := dir.Stat()
	if err != nil || !private(info, 0700) {
		dir.Close()
		return nil, errors.Join(ErrInvalid, err)
	}
	s := &Store{dir: dir}
	// A crash before rename can leave only this uncommitted file.
	if !discard {
		if _, err := os.Lstat(filepath.Join(path, "pending")); !os.IsNotExist(err) {
			dir.Close()
			return nil, ErrInvalid
		}
	} else if err := s.discardPending(); err != nil {
		dir.Close()
		return nil, err
	}
	return s, nil
}

func private(info os.FileInfo, mode os.FileMode) bool {
	const special = os.ModeSetuid | os.ModeSetgid | os.ModeSticky
	return info.Mode()&special == 0 && info.Mode().Perm() == mode && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == nil {
		return os.ErrClosed
	}
	err := s.dir.Close()
	s.dir = nil
	return err
}

func (s *Store) path(k Key) string {
	return filepath.Join(s.dir.Name(), fmt.Sprintf("volume-%08x", k.Volume))
}

// Create is only for a newly provisioned volume. Never infer a new volume
// from a missing record on a later boot.
func (s *Store) Create(k Key) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dir == nil {
		return Record{}, os.ErrClosed
	}
	if !k.valid() {
		return Record{}, ErrInvalid
	}
	if _, err := os.Lstat(s.path(k)); err == nil {
		return Record{}, os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return Record{}, err
	}
	return s.save(Record{Key: k, Generation: 1, Phase: Stopped})
}

func (s *Store) Load(k Key) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.load(k)
}

// Wake reserves a launch for a request that observed a sleeping project.
// Update compares the whole record under the writer lock, including the
// phase. A manual stop can supersede sleep without changing the generation.
func (s *Store) Wake(prev Record) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update(prev, Starting, wake)
}

// StopArmed stops an observed sleep whose next generation is already
// installed on the listener. Consume that generation without ever saving
// Starting, so a crash cannot turn this stop into a launch.
func (s *Store) StopArmed(prev Record) (Record, error) {
	if prev.Phase != Sleeping {
		return Record{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update(prev, Stopped, armedStop)
}

// Update compares the complete saved state before committing a change.
// Reserve Starting before launching a job. Persist stop or sleep before
// teardown so an interrupted shutdown cannot cause an automatic restart.
func (s *Store) Update(prev Record, next Phase) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update(prev, next, explicit)
}

type intent uint8

const (
	explicit intent = iota
	wake
	boot
	armedStop
)

func (s *Store) update(prev Record, next Phase, reason intent) (Record, error) {
	current, err := s.load(prev.Key)
	if err != nil {
		return Record{}, err
	}
	if current != prev {
		return Record{}, ErrStale
	}
	switch next {
	case Starting:
		if reason == wake && current.Phase != Sleeping {
			return Record{}, ErrNotSleeping
		}
		if (reason != boot && current.Phase != Stopped && current.Phase != Sleeping) || current.Generation == ^uint64(0) {
			return Record{}, ErrInvalid
		}
		current.Generation++
	case Ready:
		if current.Phase != Starting {
			return Record{}, ErrInvalid
		}
	case Sleeping, Stopped:
		if reason == armedStop {
			if current.Generation == ^uint64(0) {
				return Record{}, ErrInvalid
			}
			current.Generation++
		}
		if current.Phase != Starting && current.Phase != Ready && !(current.Phase == Sleeping && next == Stopped) {
			return Record{}, ErrInvalid
		}
	default:
		return Record{}, ErrInvalid
	}
	current.Phase = next
	return s.save(current)
}

// RecoverLaunch reserves a replacement for one exact interrupted launch.
// The caller must have reaped the previous process and drained its routes.
func (s *Store) RecoverLaunch(prev Record) (Record, error) {
	if prev.Phase != Starting && prev.Phase != Ready {
		return Record{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update(prev, Starting, boot)
}

// Recover runs once per volume on a fresh boot, before any jobs exist.
// Only a returned Starting record authorizes launch. A previous Ready
// record describes the old VM and cannot establish current readiness.
func (s *Store) Recover(k Key) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load(k)
	if err != nil || r.Phase == Stopped || r.Phase == Sleeping {
		return r, err
	}
	return s.update(r, Starting, boot)
}

const magic = "SFR1"

func encode(r Record) []byte {
	var b bytes.Buffer
	b.WriteString(magic)
	// Record contains only fixed-width integers and a fixed-size array.
	if err := binary.Write(&b, binary.BigEndian, r); err != nil {
		panic(err)
	}
	sum := sha256.Sum256(b.Bytes())
	b.Write(sum[:])
	return b.Bytes()
}

func (s *Store) load(k Key) (Record, error) {
	if s.dir == nil {
		return Record{}, os.ErrClosed
	}
	if !k.valid() {
		return Record{}, ErrInvalid
	}
	path := s.path(k)
	info, err := os.Lstat(path)
	if err != nil {
		return Record{}, err
	}
	var r Record
	size := len(magic) + binary.Size(r) + sha256.Size
	if !info.Mode().IsRegular() || !private(info, 0600) || info.Size() != int64(size) {
		return Record{}, ErrInvalid
	}
	f, err := os.Open(path)
	if err != nil {
		return Record{}, err
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(size)+1))
	if err = errors.Join(err, f.Close()); err != nil {
		return Record{}, err
	}
	if len(b) != size || binary.Read(bytes.NewReader(b[len(magic):]), binary.BigEndian, &r) != nil ||
		r.Key != k || r.Generation == 0 || r.Phase < Stopped || r.Phase > Sleeping || !bytes.Equal(b, encode(r)) {
		return Record{}, ErrInvalid
	}
	return r, nil
}

func (s *Store) discardPending() error {
	path := filepath.Join(s.dir.Name(), "pending")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !private(info, 0600) {
		return ErrInvalid
	}
	return os.Remove(path)
}

func (s *Store) save(r Record) (Record, error) {
	tmp := filepath.Join(s.dir.Name(), "pending")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return Record{}, err
	}
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(encode(r))
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(tmp, s.path(r.Key))
	}
	if err != nil {
		return Record{}, errors.Join(err, s.discardPending())
	}
	if err = s.dir.Sync(); err != nil {
		// The rename may have committed. Require a new open and read.
		err = errors.Join(err, s.dir.Close())
		s.dir = nil
		return Record{}, err
	}
	return r, nil
}
