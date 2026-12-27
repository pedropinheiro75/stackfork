//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// RecoverablePrepared offers recovery only after the last clean idle
// shutdown. The caller keeps the receipt separately from the disk.
func RecoverablePrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer, autoIdle bool) error {
	return runPrepared(ctx, root, base, bundle, kernel, out, &cycleRequest{repeat: true, autoIdle: autoIdle, recoverable: true})
}

// RecoverableReadURLPrepared is RepeatReadURLPrepared with a receipt at the
// last sleep. The receipt never covers the shared URL: a recovery prints its
// own single-use one. With a receipt the owner renews no read session.
func RecoverableReadURLPrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer) error {
	return runPrepared(ctx, root, base, bundle, kernel, out, &cycleRequest{repeat: true, autoIdle: true, recoverable: true, readURL: true})
}

func (r *probeReads) matches(body []byte, want string) bool {
	if r.previousHash == "" {
		return string(body) == want
	}
	value, ok := bytes.CutPrefix(body, []byte(want+":"))
	return ok && len(value) == 32 && digest(value) == r.previousHash
}

func finalSleep() recovery.Record {
	return recovery.Record{Key: recovery.Key{Project: [32]byte{1}, Volume: 1}, Generation: 3, Phase: recovery.Sleeping}
}

// The checked manifest includes the source, snapshot and allocated port.
// Only the two fixed identities and the verifier enter the receipt, never
// a user-supplied path or any request token.
func receipt(journal, manifestHash string, d *cycleDisk, valueHash string) (string, error) {
	return boundReceipt(journal, manifestHash, d, valueHash, 3)
}

func boundReceipt(journal, manifestHash string, d *cycleDisk, valueHash string, generation uint64) (string, error) {
	dir, err := os.Lstat(journal)
	if err != nil || !dir.IsDir() {
		return "", recovery.ErrInvalid
	}
	info, err := os.Lstat(d.path)
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(d.file, info) || info.Size() != 32<<20 || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return "", recovery.ErrInvalid
	}
	j, f := dir.Sys().(*syscall.Stat_t), info.Sys().(*syscall.Stat_t)
	protocol := "repeat-v1"
	if generation != 3 {
		protocol = "checkpoint-v1"
	}
	binding := fmt.Sprintf("%s sleep:%d volume:1 %s %d:%d %d:%d %d:%x %s", protocol, generation,
		manifestHash, j.Dev, j.Ino, f.Dev, f.Ino, d.expected.Size, d.expected.SHA256, valueHash)
	return digest([]byte(binding)), nil
}

func (o *probeOwner) issueReceipt(journal, manifestHash string, sleep recovery.Record, previous string) (func() error, error) {
	got, err := o.store.Load(sleep.Key)
	if err != nil || got != sleep || sleep != finalSleep() || len(previous) != 32 {
		return nil, recovery.ErrInvalid
	}
	hash := digest([]byte(previous))
	code, err := receipt(journal, manifestHash, o.disk, hash)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(journal, "wake-proof"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	// On a controlled exit the stop record might not fit on disk or the
	// directory may no longer be writable. Invalidate the existing proof
	// through its descriptor before releasing the journal lock. Abrupt
	// process loss closes the file without running this cleanup.
	revoke := func() error { return errors.Join(file.Truncate(0), file.Sync(), file.Close()) }
	_, err = file.WriteString(hash)
	if err = errors.Join(err, file.Sync()); err != nil {
		return nil, errors.Join(err, revoke())
	}
	if _, err = fmt.Fprintln(o.out, "receipt", code); err != nil {
		return nil, errors.Join(err, revoke())
	}
	return revoke, nil
}

// RecoverPrepared never provisions or repairs a volume. A trusted
// preparation, the original receipt and exclusive access are all required.
func RecoverPrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer, entry string) (result error) {
	return reopenPrepared(ctx, root, base, bundle, kernel, out, entry, recoverSleep)
}

// VerifyRecovery checks the receipt of a lost sleeping owner under the
// journal lock. It leaves the proof intact, makes no claim about the
// service port and starts no guest. RecoverPrepared checks everything again.
func VerifyRecovery(ctx context.Context, root, base, bundle, kernel, entry string) error {
	return reopenPrepared(ctx, root, base, bundle, kernel, io.Discard, entry, verifyRecovery)
}

// CancelRecovery retires the unused receipt of a lost sleeping owner. It
// makes no claim about the service port, starts no guest and leaves the
// detached disk in place.
func CancelRecovery(ctx context.Context, root, base, bundle, kernel, entry string) error {
	return reopenPrepared(ctx, root, base, bundle, kernel, io.Discard, entry, cancelRecovery)
}

// The lost owner issued the receipt while arming the next generation, so
// consume that generation like a manual stop does. Save the stop first. If
// the removal then fails, even a complete proof can no longer authorize a
// wake. A failed save must leave the proof alone.
func stopRecovery(ctx context.Context, store *recovery.Store, sleep recovery.Record, proof string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := store.StopArmed(sleep); err != nil {
		return err
	}
	return os.Remove(proof)
}

type reopenAction uint8

const (
	recoverSleep reopenAction = iota
	verifyRecovery
	cancelRecovery
	resumeCheckpoint
	verifyCheckpoint
	cancelCheckpoint
)

func reopenPrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer, entry string, action reopenAction) (result error) {
	checkpoint := action == resumeCheckpoint || action == verifyCheckpoint || action == cancelCheckpoint
	if len(entry) != 65 || entry[64] != '\n' {
		return recovery.ErrInvalid
	}
	p, err := readPrepared(root, base)
	if err != nil {
		return err
	}
	journal := filepath.Join(base, p.manifest.Project, "guest-cycle")
	store, err := recovery.OpenCommitted(journal)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close()) }()
	sleep := finalSleep()
	if checkpoint {
		saved, err := store.Load(sleep.Key)
		if err != nil || !checkpointSleep(saved) {
			return recovery.ErrStale
		}
		sleep = saved
	}
	current := func() error {
		got, err := store.Load(sleep.Key)
		if err != nil || got != sleep {
			return recovery.ErrStale
		}
		return p.current(root, base)
	}
	if err := current(); err != nil {
		return err
	}
	if err := CheckBundle(bundle, kernel); err != nil {
		return err
	}
	proof := filepath.Join(journal, "wake-proof")
	d := &cycleDisk{
		phase: probe.CycleAgain, repeat: true,
		owner: sha256.Sum256([]byte(p.manifest.Project)), path: filepath.Join(journal, "volume.img"),
	}
	if checkpoint {
		proof = filepath.Join(journal, "checkpoint-proof")
		d.phase = probe.CycleContinue
		d.next = sleep.Generation + 1
	}
	d.file, err = os.Lstat(d.path)
	if err != nil || !d.file.Mode().IsRegular() || d.file.Size() != 32<<20 || d.file.Sys().(*syscall.Stat_t).Nlink != 1 {
		return recovery.ErrInvalid
	}
	d.expected, err = recovery.InspectDisk(ctx, d.path)
	if err != nil {
		return err
	}
	var hash string
	validate := func() error {
		if err := current(); err != nil {
			return err
		}
		info, err := os.Lstat(proof)
		if err != nil || info.Mode() != 0600 || info.Sys().(*syscall.Stat_t).Nlink != 1 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return recovery.ErrInvalid
		}
		data, err := boundedFile(proof, true, 64)
		if err != nil || len(data) != 64 {
			return recovery.ErrInvalid
		}
		code, err := boundReceipt(journal, p.manifestHash, d, string(data), sleep.Generation)
		if err != nil || code != entry[:64] {
			return recovery.ErrInvalid
		}
		hash = string(data)
		return nil
	}
	if action != recoverSleep && action != resumeCheckpoint {
		if err := validate(); err != nil {
			return err
		}
		switch action {
		case cancelRecovery:
			return stopRecovery(ctx, store, sleep, proof)
		case cancelCheckpoint:
			return stopCheckpoint(ctx, store, sleep, proof)
		}
		return ctx.Err()
	}
	wait, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	port, err := forward.Reclaim(wait, forward.Service{Project: sleep.Project, Slot: 1}, p.manifest.Ports[0].Host, validate)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, port.Close(context.Background())) }()
	// Reclaim can wait for previous TCP connections. Check all bytes again
	// before consuming the proof. attach repeats this before any launch.
	if got, err := recovery.InspectDisk(ctx, d.path); err != nil || got != d.expected {
		return recovery.ErrInvalid
	}
	if err := validate(); err != nil {
		return err
	}
	if err := os.Remove(proof); err != nil {
		return err
	}
	owner := probeOwner{
		bundle: bundle, kernel: kernel, store: store, port: port, disk: d, out: out,
		current: func() error { return p.current(root, base) },
	}
	return owner.armRead(ctx, sleep, "", hash)
}
