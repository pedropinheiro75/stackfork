//go:build enginevm

package apple

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// ErrStatusAttempt reports a failure after this call claimed the
// preparation. Its disk may or may not hold the record. Never retry it.
var ErrStatusAttempt = errors.New("unfinished build status attempt")

var errStatusClaimed = errors.New("build status preparation already used")

const (
	statusJournal     = "guest-status"
	statusReceiptFile = "stored.json"
)

// The status launcher requires this type, which only readPreparedStatus
// returns. The API launcher takes preparedAPI instead.
type preparedStatus preparedSample

func readPreparedStatus(root, base string) (preparedStatus, error) {
	p, err := readSample(root, base, statusPlan)
	if err != nil {
		return preparedStatus{}, err
	}
	for _, dir := range []string{base, filepath.Join(base, p.manifest.Project)} {
		if err := checkPrivateDir(dir); err != nil {
			return preparedStatus{}, err
		}
	}
	return preparedStatus(p), nil
}

// checkPrivateDir refuses a directory that another account can use or
// that a link in any part of the path leads to.
func checkPrivateDir(path string) error {
	const noFollowAny = 0x20000000
	dir, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|noFollowAny, 0)
	if err != nil {
		return composeplan.ErrIdentity
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil || info.Mode() != os.ModeDir|0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return composeplan.ErrIdentity
	}
	return nil
}

// current refuses another valid preparation at the same path too.
func (p preparedStatus) current(root, base string) error {
	got, err := readPreparedStatus(root, base)
	if err != nil || got.manifestHash != p.manifestHash {
		return composeplan.ErrIdentity
	}
	return nil
}

// owner binds the disk to this manifest, project, image and allocation.
// A later read can derive it again from the same preparation.
func (p preparedStatus) owner() [32]byte {
	port := p.manifest.Ports[0]
	return sha256.Sum256(fmt.Appendf(nil, "stackfork/status-owner/v1\n%s\n%s\n%s\n%s %d %d\n",
		p.manifestHash, p.manifest.Project, guest.StatusPin, port.Service, port.Target, port.Host))
}

// statusReceipt is the last file of a finished attempt. It says that the
// guest stored the caller's record, returned it and released this disk.
// It does not say that the build ran or that the port is still reserved.
// Identity covers the owner, record and image, so the receipt never
// spells out the record.
type statusReceipt struct {
	Version    int    `json:"version"`
	Manifest   string `json:"manifest_sha256"`
	Identity   string `json:"identity"`
	DiskSize   int64  `json:"disk_size"`
	DiskSHA256 string `json:"disk_sha256"`
}

// receipt describes one detached disk. A later read builds the same value
// from the files that it finds.
func (p preparedStatus) receipt(session statusSession, disk recovery.Disk) statusReceipt {
	identity := session.identity()
	return statusReceipt{
		Version: 1, Manifest: p.manifestHash, Identity: hex.EncodeToString(identity[:]),
		DiskSize: disk.Size, DiskSHA256: hex.EncodeToString(disk.SHA256[:]),
	}
}

// statusPort is the reservation held by one attempt. Wait returns when the
// listener fails or Close stops it.
type statusPort interface {
	Wait() error
	Close(context.Context) error
}

func reserveStatus(service forward.Service, port int) (statusPort, error) {
	return forward.Reserve(service, port)
}

// CreateStatus boots the pinned status program once on a prepared checkout,
// stores the record in entry on a new private disk and reads it back.
// The disk and journal stay under the preparation. Each preparation gets
// one attempt, whatever its outcome.
func CreateStatus(ctx context.Context, root, base, bundle, kernel, entry string) error {
	return createStatusWith(ctx, root, base, bundle, kernel, entry, macPower, reserveStatus)
}

func createStatusWith(ctx context.Context, root, base, bundle, kernel, entry string, power func() (powerState, error), reserve func(forward.Service, int) (statusPort, error)) (result error) {
	record, err := buildstatus.ParseRecord(entry)
	if err != nil {
		return err
	}
	p, err := readPreparedStatus(root, base)
	if err != nil {
		return err
	}
	session, err := newStatusSession("status:create", p.owner(), record)
	if err != nil {
		return err
	}
	// Refuse a used preparation before touching the port. Mkdir below
	// remains the exclusive check.
	journal := filepath.Join(base, p.manifest.Project, statusJournal)
	if _, err := os.Lstat(journal); !os.IsNotExist(err) {
		return errStatusClaimed
	}
	if kernel == "" {
		return errBootFile
	}
	if err := CheckStatusBundle(bundle, kernel); err != nil {
		return err
	}
	blank, err := blankTemplate(bundle)
	if err != nil {
		return err
	}

	claimed := false
	defer func() {
		if claimed && result != nil {
			result = errors.Join(ErrStatusAttempt, result)
		}
	}()
	// Hold the allocation until the disk is detached. Without a route the
	// listener closes every connection.
	port, err := reserve(forward.Service{Project: session.owner, Slot: 1}, p.manifest.Ports[0].Host)
	if err != nil {
		return err
	}
	// A listener failure frees the port, so it must interrupt the work.
	// Only ctx tells whether the caller canceled, because an ordinary close
	// ends work too.
	work, interrupt := context.WithCancel(ctx)
	waited := make(chan error, 1)
	go func() {
		err := port.Wait()
		interrupt()
		waited <- err
	}()
	release := sync.OnceValue(func() error {
		return errors.Join(port.Close(context.Background()), <-waited)
	})
	defer func() { result = errors.Join(result, release()) }()
	if err := p.current(root, base); err != nil {
		return err
	}
	if err := work.Err(); err != nil {
		return err
	}

	// A new relay link could repeat a write whose reply was lost. This
	// directory is the only claim, and nothing here ever removes it.
	if err := os.Mkdir(journal, 0700); err != nil {
		return err
	}
	claimed = true
	store, err := recovery.Open(journal)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close()) }()
	attempt, err := store.Create(recovery.Key{Project: session.owner, Volume: 1})
	if err != nil {
		return err
	}
	save := func(next recovery.Phase) error {
		saved, err := store.Update(attempt, next)
		if err == nil {
			attempt = saved
		}
		return err
	}
	defer func() {
		if result != nil && attempt.Phase != recovery.Stopped {
			result = errors.Join(result, save(recovery.Stopped))
		}
	}()
	disk, err := newStatusDisk(work, filepath.Join(bundle, "blank.img"), journal, blank)
	if err != nil {
		return err
	}
	if err := save(recovery.Starting); err != nil {
		return err
	}
	launch := statusLaunch{
		session: session, disk: disk, bundle: bundle, kernel: kernel,
		power: power, save: save,
		current: func() error { return p.current(root, base) },
	}
	stored, err := launch.run(work, filepath.Join(journal, "boot"))
	if err != nil {
		return err
	}
	// A guest that replied without a write did not store the record.
	if stored == blank {
		return recovery.ErrInvalid
	}
	// The launcher has exited. Any listener failure up to here must prevent
	// the receipt, even one that came too late to interrupt the work.
	if err := release(); err != nil {
		return err
	}
	if err := p.current(root, base); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return state.WritePrivate(filepath.Join(journal, statusReceiptFile), p.receipt(session, stored))
}

// statusDisk follows one private inode from a verified copy to the
// detached image.
type statusDisk struct {
	path  string
	file  os.FileInfo
	start recovery.Disk
}

// newStatusDisk copies source into dir. The guest only ever gets the copy.
func newStatusDisk(ctx context.Context, source, dir string, start recovery.Disk) (statusDisk, error) {
	d := statusDisk{path: filepath.Join(dir, "volume.img"), start: start}
	if err := recovery.CopyDisk(ctx, source, d.path, start); err != nil {
		return statusDisk{}, err
	}
	var err error
	d.file, err = os.Lstat(d.path)
	return d, err
}

// attach links the original inode into the boot directory and checks the
// bytes at the name the launcher will open.
func (d statusDisk) attach(ctx context.Context, dir string) error {
	path := filepath.Join(dir, "volume.img")
	if err := os.Link(d.path, path); err != nil {
		return err
	}
	got, err := d.inspect(ctx, path, 2)
	if err != nil {
		return err
	}
	if got != d.start {
		return recovery.ErrInvalid
	}
	return nil
}

// freeze identifies the image after the launcher has exited. It drops the
// boot link and checks the remaining name again.
func (d statusDisk) freeze(ctx context.Context, dir string) (recovery.Disk, error) {
	path := filepath.Join(dir, "volume.img")
	written, err := d.inspect(ctx, path, 2)
	if err != nil {
		return recovery.Disk{}, err
	}
	if err := os.Remove(path); err != nil {
		return recovery.Disk{}, err
	}
	detached, err := d.inspect(ctx, d.path, 1)
	if err != nil {
		return recovery.Disk{}, err
	}
	if detached != written {
		return recovery.Disk{}, recovery.ErrInvalid
	}
	return detached, nil
}

// inspect hashes the image only while path is the original inode with
// exactly the expected links. No guest may hold the disk.
func (d statusDisk) inspect(ctx context.Context, path string, links uint16) (recovery.Disk, error) {
	original := func() bool {
		info, err := os.Lstat(path)
		return err == nil && os.SameFile(d.file, info) && info.Sys().(*syscall.Stat_t).Nlink == links
	}
	if !original() {
		return recovery.Disk{}, recovery.ErrInvalid
	}
	got, err := recovery.InspectDisk(ctx, path)
	if err != nil {
		return recovery.Disk{}, err
	}
	if got.Size != d.start.Size || !original() {
		return recovery.Disk{}, recovery.ErrInvalid
	}
	return got, nil
}
