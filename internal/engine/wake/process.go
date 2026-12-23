//go:build darwin || linux

package wake

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
)

var ErrUnexpectedExit = errors.New("guest launcher exited before retirement")

// Process owns the wait for one trusted foreground VM launcher.
type Process struct {
	gate       *Gate
	boot       *session.Boot
	ctx        context.Context
	route      relay.Route
	starting   recovery.Record
	connecting atomic.Bool
	link       *relay.Link
	client     *control.Client // published with the link when the gate becomes ready
	force      context.CancelFunc
	finish     teardown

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
// Supply the boot owning the host end and pass the guest end in ExtraFiles. Keep
// ctx alive through shutdown. Call Wait before reusing the disk or port.
func (g *Gate) Launch(ctx context.Context, expected recovery.Record, boot *session.Boot, cmd *exec.Cmd) (*Process, error) {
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
	var route relay.Route
	if match {
		route = relay.Route{Project: expected.Project, Generation: expected.Generation, Service: g.demand.route.Slot}
	}
	g.mu.Unlock()
	if !match {
		return nil, recovery.ErrStale
	}
	if !boot.Allows(route) {
		return nil, session.ErrRetired
	}
	p := &Process{gate: g, boot: boot, ctx: ctx, route: route, starting: expected, done: make(chan struct{})}
	if _, err := g.claim(ctx, p); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, g.Stop())
	}
	// Claim may have waited for the first request.
	if !boot.Allows(route) {
		g.Interrupt()
		return nil, session.ErrRetired
	}
	if err := g.launchFailure(); err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, g.Stop())
	}
	lifetime, force := context.WithCancel(ctx)
	p.force = force
	p.finish.done = make(chan struct{})
	go p.supervise(lifetime, g, cmd)
	return p, nil
}

func (g *Gate) launchFailure() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.failure
}

// Preserve an earlier sleep or stop, including a failed journal write.
func (g *Gate) interruptIfActive(cause error) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failure != nil {
		return false
	}
	g.interrupted = true
	g.retire(cause)
	return true
}

func (p *Process) supervise(ctx context.Context, g *Gate, cmd *exec.Cmd) {
	defer close(p.done)
	defer p.force()
	exit := make(chan error, 1)
	go func() { exit <- cmd.Wait() }()
	retired := g.Done()
	for {
		select {
		case err := <-exit:
			p.err = err
			if g.interruptIfActive(context.Canceled) {
				// Even a clean exit is unexpected while serving.
				p.err = errors.Join(ErrUnexpectedExit, err)
				select {
				case <-g.ready:
				default:
					p.err = errors.Join(ErrStartupLost, p.err)
				}
			} else if g.launchFailure() == ErrStartupLost {
				p.err = errors.Join(ErrStartupLost, ErrUnexpectedExit, err)
			}
			return
		case <-ctx.Done():
			p.err = ctx.Err()
			g.interruptIfActive(context.Canceled)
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
