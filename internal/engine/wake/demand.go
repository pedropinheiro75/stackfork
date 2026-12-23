//go:build darwin || linux

package wake

import (
	"context"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// All fields are protected by the gate lock. The listener belongs to the
// service and outlives this generation.
type demand struct {
	port      *forward.Port
	route     forward.Route
	requested chan struct{} // nil for an explicit start or replacement, claimed only by Launch
	claimed   bool
	process   *Process
}

// Arm connects an observed sleep to the next generation of an existing
// listener. The handler must validate the request before calling Join.
// Install it before lending the gate to any other caller.
func (g *Gate) Arm(sleep recovery.Record, port *forward.Port, route forward.Route, serve forward.Handler) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failure != nil {
		return g.failure
	}
	if port == nil || serve == nil || g.demand != nil || sleep.Phase != recovery.Sleeping || sleep.Generation == ^uint64(0) {
		return recovery.ErrInvalid
	}
	if sleep != g.record || route.Project != sleep.Project || route.Generation != sleep.Generation+1 {
		return recovery.ErrStale
	}
	if err := g.checkSaved(); err != nil {
		return err
	}
	if err := port.Activate(route, serve); err != nil {
		return err
	}
	g.demand = &demand{port: port, route: route, requested: make(chan struct{})}
	return nil
}

// Claim waits for demand and gives one supervisor the saved reservation.
// Use the supervisor's context. Losing a client cannot abort startup.
// Monitor Done through launch and call Stop on a launch failure.
func (g *Gate) Claim(ctx context.Context) (recovery.Record, error) {
	return g.claim(ctx, nil)
}

func (g *Gate) claim(ctx context.Context, process *Process) (recovery.Record, error) {
	g.mu.Lock()
	d := g.demand
	g.mu.Unlock()
	if d == nil {
		return recovery.Record{}, recovery.ErrInvalid
	}
	if d.requested == nil {
		if process == nil {
			return recovery.Record{}, recovery.ErrInvalid
		}
	} else {
		select {
		case <-ctx.Done():
			return recovery.Record{}, ctx.Err()
		case <-g.Done():
		case <-d.requested:
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failure != nil {
		return recovery.Record{}, g.failure
	}
	if d.claimed || g.record.Phase != recovery.Starting {
		return recovery.Record{}, recovery.ErrStale
	}
	if err := g.checkSaved(); err != nil {
		g.retire(err)
		return recovery.Record{}, err
	}
	if !time.Now().Before(g.deadline) {
		g.finish(recovery.Stopped, context.DeadlineExceeded)
		return recovery.Record{}, g.failure
	}
	if err := ctx.Err(); err != nil {
		return recovery.Record{}, err
	}
	d.claimed = true
	d.process = process
	return g.record, nil
}

// Caller holds g.mu.
func (g *Gate) checkSaved() error {
	saved, err := g.store.Load(g.record.Key)
	if err == nil && saved != g.record {
		return recovery.ErrStale
	}
	return err
}

// Drain interrupts the retired route and waits for its handlers to exit.
// After a timeout call Drain again before arming the next generation.
func (g *Gate) Drain(ctx context.Context) error {
	g.mu.Lock()
	d, retired := g.demand, g.failure != nil
	g.mu.Unlock()
	if d == nil || !retired {
		return recovery.ErrInvalid
	}
	return d.port.Retire(ctx, d.route)
}
