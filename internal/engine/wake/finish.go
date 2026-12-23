//go:build darwin || linux

package wake

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// ExitMode chooses the control operation after admission has closed.
type ExitMode uint8

const (
	Graceful ExitMode = iota + 1
	Disconnect
)

type teardown struct {
	once    sync.Once
	mode    ExitMode
	done    chan struct{}
	result  error
	cleanup error
}

// Finish drains this generation without releasing the listener. Stop, sleep
// or interrupt the gate first. The first deadline bounds graceful shutdown.
// If a wait expires, repeat it with the same mode to join the cleanup.
func (p *Process) Finish(ctx context.Context, mode ExitMode) error {
	if _, ok := ctx.Deadline(); !ok || (mode != Graceful && mode != Disconnect) || p.gate.launchFailure() == nil {
		return recovery.ErrInvalid
	}
	f := &p.finish
	f.once.Do(func() {
		f.mode = mode
		go p.teardown(ctx, mode)
	})
	if f.mode != mode {
		return recovery.ErrInvalid
	}
	select {
	case <-f.done:
		return f.result
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *Process) teardown(ctx context.Context, mode ExitMode) {
	f := &p.finish
	defer close(f.done)
	defer p.force()
	g := p.gate
	// A slow handler or a guest that never answers must not keep the
	// launcher alive beyond the first caller's deadline.
	stop := context.AfterFunc(ctx, p.force)
	defer stop()
	drain := g.Drain(ctx)
	var shutdown error
	select {
	case <-g.ready:
		if drain == nil && mode == Graceful {
			shutdown = p.client.Shutdown(ctx)
		} else {
			shutdown = p.client.Close()
		}
	default:
		// A pending launcher is already being aborted by supervise.
	}
	if shutdown != nil || drain != nil {
		p.force()
	}
	exit := p.Wait()
	// Revoke the original wire before waiting again for any callbacks
	// that were still draining at the deadline. Never grant a retry on
	// a failed close, even when the launcher has exited successfully.
	retire := p.boot.Retire(context.Background())
	drained := drain
	if drain != nil {
		drained = g.Drain(context.Background())
	}
	f.cleanup = errors.Join(drained, retire)
	g.mu.Lock()
	cause := g.failure
	if cause == context.Canceled && !g.interrupted {
		cause = nil
	}
	g.mu.Unlock()
	f.result = errors.Join(cause, drain, shutdown, exit, f.cleanup)
}

// Recover reserves the next generation only for this interrupted launch.
// It never starts a process. Check the disk before retrying any write.
func (p *Process) Recover() (recovery.Record, error) {
	select {
	case <-p.finish.done:
	default:
		return recovery.Record{}, recovery.ErrInvalid
	}
	if err := p.finish.cleanup; err != nil {
		return recovery.Record{}, err
	}
	g := p.gate
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.interrupted || g.saveFailed {
		return recovery.Record{}, recovery.ErrInvalid
	}
	return g.store.RecoverLaunch(g.record)
}

// PrepareReplacement reserves one explicit restart instead of calling Recover
// separately. It keeps the old listener and service. The handler can run before
// this method returns. Use the supplied gate to wait for authenticated service
// with DispatchService. Launch the new process within timeout.
func (p *Process) PrepareReplacement(timeout time.Duration, serve func(context.Context, *Gate, forward.Route, net.Conn)) (*Gate, recovery.Record, error) {
	if timeout <= 0 || serve == nil {
		return nil, recovery.Record{}, recovery.ErrInvalid
	}
	r, err := p.Recover()
	if err != nil {
		return nil, recovery.Record{}, err
	}
	old := p.gate.demand
	route := forward.Route{Service: old.route.Service, Generation: r.Generation}
	g := newGate(p.gate.store, r)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.timeout = timeout
	g.demand = &demand{port: old.port, route: route}
	err = old.port.Activate(route, func(ctx context.Context, route forward.Route, c net.Conn) {
		serve(ctx, g, route, c)
	})
	if err != nil {
		return nil, recovery.Record{}, errors.Join(err, g.finish(recovery.Stopped, err))
	}
	g.startTimer()
	return g, r, nil
}
