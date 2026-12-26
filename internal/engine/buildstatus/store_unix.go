//go:build darwin || linux

package buildstatus

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Store requires a trusted private directory and exclusive access for
// the whole operation. The guest supervisor owns the volume lease.
type Store struct {
	Dir      string
	UID, GID uint32
}

var errFile = errors.New("invalid build status file")

func (s Store) validDir() bool {
	if !filepath.IsAbs(s.Dir) || s.Dir != filepath.Clean(s.Dir) {
		return false
	}
	info, err := os.Lstat(s.Dir)
	return err == nil && info.IsDir()
}

func (s Store) private(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.Mode() == 0600 && st.Uid == s.UID && st.Gid == s.GID && st.Nlink == 1
}

func (s Store) syncDir() error {
	dir, err := os.Open(s.Dir)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

func absent(path string) error {
	_, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err == nil {
		return os.ErrExist
	}
	return err
}

// Create saves the only result for this volume. On any error after the
// rename the result may already be committed. Never retry the write.
func (s Store) Create(r Record) error {
	if !s.validDir() {
		return errFile
	}
	data, err := r.Encode()
	if err != nil {
		return err
	}
	value := filepath.Join(s.Dir, "value")
	if err := absent(value); err != nil {
		return err
	}
	pending := filepath.Join(s.Dir, "pending")
	f, err := os.OpenFile(pending, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil || !s.private(info) {
		f.Close()
		return errFile
	}
	if _, err = f.WriteString(data); err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	// A previous creator could have finished between the first check
	// and our exclusive open of pending.
	if err := absent(value); err != nil {
		return err
	}
	if err := os.Rename(pending, value); err != nil {
		return err
	}
	if err := s.syncDir(); err != nil {
		return err
	}
	if saved, err := s.Open(); err != nil || saved != r {
		return errFile
	}
	return nil
}

// Open reads only the committed file and leaves any pending file alone.
func (s Store) Open() (Record, error) {
	if !s.validDir() {
		return Record{}, errFile
	}
	path := filepath.Join(s.Dir, "value")
	before, err := os.Lstat(path)
	if err != nil || !s.private(before) || before.Size() != RecordSize {
		return Record{}, errFile
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Record{}, err
	}
	info, err := f.Stat()
	if err != nil || !os.SameFile(before, info) || !s.private(info) || info.Size() != RecordSize {
		f.Close()
		return Record{}, errFile
	}
	data, err := io.ReadAll(io.LimitReader(f, RecordSize+1))
	if err := errors.Join(err, f.Close()); err != nil {
		return Record{}, err
	}
	return ParseRecord(string(data))
}

// Recover checks the committed record before discarding a private staging
// file. A pending file alone can never supply the recorded result.
func (s Store) Recover() (Record, error) {
	r, err := s.Open()
	if err != nil {
		return Record{}, err
	}
	path := filepath.Join(s.Dir, "pending")
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return r, nil
	}
	if err != nil || !s.private(info) || info.Size() > RecordSize {
		return Record{}, errFile
	}
	if err := os.Remove(path); err != nil {
		return Record{}, err
	}
	if err := s.syncDir(); err != nil {
		return Record{}, err
	}
	return r, nil
}
