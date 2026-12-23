//go:build darwin || linux

package wake

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

var ErrUnexpectedExit = errors.New("guest launcher exited before retirement")

// Process owns the wait for one trusted foreground VM launcher.
type Process struct {
	done chan struct{}
	err  error
}

// Wait reports the same result to every caller after the child is reaped.
func (p *Process) Wait() error {
	<-p.done
	return p.err
}

// Launch takes ownership of a fresh command prepared by the supervisor.
// The caller verifies the executable and supplies its private inputs.
// Use exec.Command and pass the control connection in ExtraFiles. Keep
// ctx alive through shutdown. Call Wait before reusing the disk or port.
func (g *Gate) Launch(ctx context.Context, expected recovery.Record, cmd *exec.Cmd) (*Process, error) {
	if _, ok := ctx.Deadline(); !ok || cmd == nil || cmd.Process != nil || cmd.Cancel != nil ||
		!filepath.IsAbs(cmd.Path) || len(cmd.Args) == 0 || cmd.Args[0] != cmd.Path ||
		!filepath.IsAbs(cmd.Dir) || cmd.Env == nil ||
		cmd.Stdin != nil || cmd.Stdout != nil || cmd.Stderr != nil {
		return nil, recovery.ErrInvalid
	}
	// Reject a command for the wrong launch without consuming demand.
	g.mu.Lock()
	match := g.demand != nil && expected.Phase == recovery.Starting &&
		expected.Key == g.record.Key && expected.Generation == g.demand.route.Generation
	g.mu.Unlock()
	if !match {
		return nil, recovery.ErrStale
	}
	if _, err := g.Claim(ctx); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, g.Stop())
	}
	if err := g.launchFailure(); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, g.Stop())
	}
	p := &Process{done: make(chan struct{})}
	go p.supervise(ctx, g, cmd)
	return p, nil
}

func (g *Gate) launchFailure() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.failure
}

// Preserve an earlier sleep or stop, including a failed journal write.
func (g *Gate) launcherLost() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failure != nil {
		return false
	}
	g.interrupted = true
	g.retire(context.Canceled)
	return true
}

func (p *Process) supervise(ctx context.Context, g *Gate, cmd *exec.Cmd) {
	defer close(p.done)
	exit := make(chan error, 1)
	go func() { exit <- cmd.Wait() }()
	retired := g.Done()
	for {
		select {
		case err := <-exit:
			p.err = err
			if g.launcherLost() {
				// Even a clean exit is unexpected while serving. The
				// saved intent belongs to recovery after teardown.
				p.err = errors.Join(ErrUnexpectedExit, err)
			}
			return
		case <-ctx.Done():
			p.err = ctx.Err()
			g.launcherLost()
		case <-retired:
			select {
			case <-g.ready:
				// The supervisor sends shutdown over the control link.
				// Keep enforcing its deadline while the guest exits.
				retired = nil
				continue
			default:
				p.err = g.launchFailure()
			}
		}
		err := cmd.Process.Kill()
		if errors.Is(err, os.ErrProcessDone) {
			err = nil
		}
		p.err = errors.Join(p.err, err, <-exit)
		return
	}
}
