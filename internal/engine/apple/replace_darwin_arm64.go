//go:build enginevm

package apple

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

// RehearseLoss explicitly interrupts the first launcher of a new disposable
// trial. It never targets an existing launch or takes a process ID.
func RehearseLoss(ctx context.Context, root, base, bundle, kernel string, out io.Writer) error {
	return runPrepared(ctx, root, base, bundle, kernel, out, &cycleRequest{rehearse: true})
}

func finishKilled(p *wake.Process) error {
	exit := p.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	shutdown := p.Finish(ctx, wake.Disconnect)
	if ctx.Err() != nil {
		// Join the same teardown before the boot directory is removed.
		join, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		return errors.Join(ctx.Err(), p.Finish(join, wake.Disconnect))
	}
	var status *exec.ExitError
	if !errors.Is(exit, wake.ErrUnexpectedExit) || errors.Is(exit, wake.ErrStartupLost) || !errors.As(exit, &status) ||
		status.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL || !errors.Is(shutdown, wake.ErrUnexpectedExit) {
		return errors.Join(recovery.ErrInvalid, exit, shutdown)
	}
	// PrepareReplacement independently requires a successful drain and
	// boot retirement, even though Finish reports the expected exit.
	return nil
}

func (o *probeOwner) replace(ctx context.Context, first recovery.Record, previous string, exit error) (result error) {
	// Until the new reservation succeeds the interrupted launch is still
	// Ready on disk. Stop only that exact record if the exercise fails.
	prior := first
	prior.Phase = recovery.Ready
	reserved := false
	defer func() {
		if !reserved {
			_, err := o.store.Update(prior, recovery.Stopped)
			if !errors.Is(err, recovery.ErrStale) {
				result = errors.Join(result, err)
			}
		}
	}()
	if exit != nil {
		return exit
	}
	if err := o.prepareRead(ctx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if o.lost == nil {
		return recovery.ErrInvalid
	}
	reads := o.requests()
	reads.previous = previous
	gate, start, err := o.lost.PrepareReplacement(12*time.Second, reads.serve)
	if err != nil {
		return err
	}
	reserved = true
	want := first
	want.Generation++
	if start != want || previous == "" || reads.write {
		return errors.Join(recovery.ErrInvalid, gate.Stop(), gate.Drain(context.Background()))
	}
	return o.run(ctx, gate, start, reads)
}
