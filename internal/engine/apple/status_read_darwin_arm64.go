//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

var errStatusEvidence = errors.New("no matching stored build status")

// A finished attempt leaves this generation in its journal. Creation saves
// the first one and reserves the second for its only boot.
const statusStoredGeneration = 2

// ReadStatus confirms that a finished attempt stored the record in entry.
// It boots the pinned status program on a private copy of the detached
// disk, and the guest must return the record for a fresh challenge. The
// receipt cannot replace that boot or the caller's record. It only shows
// that the saved files belong together.
//
// The journal lock excludes the writer and other readers for the whole
// call. Nothing under the preparation changes, whatever the outcome. The
// call opens no listener and makes no claim about the service port.
func ReadStatus(ctx context.Context, root, base, bundle, kernel, entry string) error {
	return readStatusWith(ctx, root, base, bundle, kernel, entry, "/private/tmp", macPower)
}

// readStatusWith keeps its only copy of the disk in a new directory in temp.
func readStatusWith(ctx context.Context, root, base, bundle, kernel, entry, temp string, power func() (powerState, error)) (result error) {
	record, err := buildstatus.ParseRecord(entry)
	if err != nil {
		return err
	}
	p, err := readPreparedStatus(root, base)
	if err != nil {
		return err
	}
	session, err := newStatusSession("status:resume", p.owner(), record)
	if err != nil {
		return err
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

	// OpenCommitted keeps a pending update as evidence and refuses it.
	journal := filepath.Join(base, p.manifest.Project, statusJournal)
	store, err := recovery.OpenCommitted(journal)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close()) }()
	stored, err := p.inspectStored(ctx, store, journal, session, blank.Size)
	if err != nil {
		return err
	}
	if err := p.current(root, base); err != nil {
		return err
	}

	// The process ID tells a leftover copy apart from one still in use.
	dir, err := os.MkdirTemp(temp, fmt.Sprintf("sf-read-%d-", os.Getpid()))
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(dir)) }()
	disk, err := newStatusDisk(ctx, filepath.Join(journal, "volume.img"), dir, stored.disk)
	if err != nil {
		return err
	}
	launch := statusLaunch{
		session: session, disk: disk, bundle: bundle, kernel: kernel,
		power: power,
		// The journal describes the original disk, which stays stopped.
		save:    func(recovery.Phase) error { return nil },
		current: func() error { return p.current(root, base) },
	}
	// Mounting may change the copy, so its final digest proves nothing.
	if _, err := launch.run(ctx, filepath.Join(dir, "boot")); err != nil {
		return err
	}

	after, err := p.inspectStored(ctx, store, journal, session, blank.Size)
	if err != nil {
		return err
	}
	if after != stored {
		return errStatusEvidence
	}
	if err := p.current(root, base); err != nil {
		return err
	}
	return ctx.Err()
}

// storedStatus identifies the files of one finished attempt. The disk
// digest also fixes the only receipt and journal bytes that are accepted.
type storedStatus struct {
	disk  recovery.Disk
	files [4]statusFile
}

// statusFile leaves out the access time, which a read may change.
type statusFile struct {
	device   int32
	inode    uint64
	links    uint16
	modified syscall.Timespec
}

// inspectStored accepts only a stopped journal, a detached disk and the
// exact receipt for this preparation and record. The caller holds the
// journal lock.
func (p preparedStatus) inspectStored(ctx context.Context, store *recovery.Store, journal string, session statusSession, size int64) (storedStatus, error) {
	files, err := statusFiles(journal)
	if err != nil {
		return storedStatus{}, err
	}
	want := recovery.Record{
		Key:        recovery.Key{Project: session.owner, Volume: 1},
		Generation: statusStoredGeneration, Phase: recovery.Stopped,
	}
	if got, err := store.Load(want.Key); err != nil || got != want {
		return storedStatus{}, errors.Join(errStatusEvidence, err)
	}
	disk, err := recovery.InspectDisk(ctx, filepath.Join(journal, "volume.img"))
	if err != nil {
		return storedStatus{}, err
	}
	// Require WritePrivate's encoding, including its final newline.
	receipt, err := json.MarshalIndent(p.receipt(session, disk), "", "  ")
	if err != nil {
		return storedStatus{}, err
	}
	saved, err := trialFile(filepath.Join(journal, statusReceiptFile), true)
	if err != nil || disk.Size != size || !bytes.Equal(saved, append(receipt, '\n')) {
		return storedStatus{}, errStatusEvidence
	}
	// The checks above used names. Require the same files behind them.
	if again, err := statusFiles(journal); err != nil || again != files {
		return storedStatus{}, errStatusEvidence
	}
	return storedStatus{disk: disk, files: files}, nil
}

// statusFiles identifies the journal directory and its three files. It
// refuses any other entry, such as boot files or an unfinished update.
func statusFiles(journal string) (files [4]statusFile, err error) {
	if err := checkPrivateDir(journal); err != nil {
		return files, err
	}
	entries, err := os.ReadDir(journal)
	if err != nil {
		return files, err
	}
	// ReadDir sorts the names and reports them as they are on disk.
	names := []string{statusReceiptFile, "volume-00000001", "volume.img"}
	if len(entries) != len(names) {
		return files, errStatusEvidence
	}
	for i, path := range append([]string{""}, names...) {
		info, err := os.Lstat(filepath.Join(journal, path))
		if err != nil {
			return files, err
		}
		st := info.Sys().(*syscall.Stat_t)
		// A second link could still belong to a launcher.
		if i > 0 && (entries[i-1].Name() != path || info.Mode() != 0600 || st.Nlink != 1 || st.Uid != uint32(os.Geteuid())) {
			return files, errStatusEvidence
		}
		files[i] = statusFile{st.Dev, st.Ino, st.Nlink, st.Mtimespec}
	}
	return files, nil
}
