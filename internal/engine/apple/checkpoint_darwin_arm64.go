//go:build enginevm

package apple

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// The local operator selects a session count before provisioning. A read
// request can finish early but cannot create or move this boundary.
type trialCheckpoint struct {
	generation uint64
	manifest   string
	code       string
}

// RepeatCheckpointPrepared is RepeatReadURLPrepared with a planned exit after
// this many renewed sessions. It returns the receipt only once the port and the
// journal are released. A trial that ends earlier returns no receipt.
func RepeatCheckpointPrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer, after uint32) (string, error) {
	if after < 2 {
		return "", recovery.ErrInvalid
	}
	// The first wake is generation 3.
	checkpoint := trialCheckpoint{generation: uint64(after) + 2}
	err := runPrepared(ctx, root, base, bundle, kernel, out, &cycleRequest{
		checkpoint: &checkpoint,
		repeat:     true,
		autoIdle:   true,
		readURL:    true,
	})
	if err != nil {
		return "", err
	}
	return checkpoint.code, nil
}

func checkpointSleep(r recovery.Record) bool {
	return r.Key == finalSleep().Key && r.Phase == recovery.Sleeping &&
		r.Generation >= 4 && r.Generation <= uint64(^uint32(0))+2
}

// prepareRead has already inspected the detached disk and the checkout.
// Keep the receipt private until the writer and listener have closed.
func (o *probeOwner) saveCheckpoint(ctx context.Context, sleep recovery.Record, previous string) error {
	c := o.checkpoint
	if !checkpointSleep(sleep) || c.generation != sleep.Generation || len(previous) != 32 {
		return recovery.ErrInvalid
	}
	got, err := o.store.Load(sleep.Key)
	if err != nil || got != sleep {
		return recovery.ErrStale
	}
	journal := filepath.Dir(o.disk.path)
	hash := digest([]byte(previous))
	code, err := boundReceipt(journal, c.manifest, o.disk, hash, sleep.Generation)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	path := filepath.Join(journal, "checkpoint-proof")
	proof, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = proof.WriteString(hash)
	// A full verifier may already exist on error. Invalidate it through
	// the open file even if the directory no longer allows removal.
	if err = errors.Join(err, proof.Sync(), ctx.Err()); err != nil {
		return errors.Join(err, proof.Truncate(0), proof.Sync(), proof.Close(), os.Remove(path))
	}
	if err := errors.Join(proof.Close(), ctx.Err()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	c.code = code
	return nil
}

// ResumePrepared consumes a detached checkpoint before arming one last
// read. Only the fresh GET can start the new guest.
func ResumePrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer, entry string) error {
	return reopenPrepared(ctx, root, base, bundle, kernel, out, entry, resumeCheckpoint)
}

// VerifyCheckpoint checks the receipt under the journal lock. It leaves
// the checkpoint intact and makes no claim about the service port.
func VerifyCheckpoint(ctx context.Context, root, base, bundle, kernel, entry string) error {
	return reopenPrepared(ctx, root, base, bundle, kernel, io.Discard, entry, verifyCheckpoint)
}

// CancelCheckpoint retires an unused receipt without claiming the service
// port or booting the guest. The detached disk stays in place.
func CancelCheckpoint(ctx context.Context, root, base, bundle, kernel, entry string) error {
	return reopenPrepared(ctx, root, base, bundle, kernel, io.Discard, entry, cancelCheckpoint)
}

// Commit the stop first. If unlink fails, even a complete verifier can
// no longer authorize a resume. A failed save must leave the proof alone.
func stopCheckpoint(ctx context.Context, store *recovery.Store, sleep recovery.Record, proof string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := store.Update(sleep, recovery.Stopped); err != nil {
		return err
	}
	return os.Remove(proof)
}
