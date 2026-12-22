//go:build enginevm && enginecli

package apple

import (
	"context"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

// Hold an admitted GET on each route. The guest serves the peer only
// after it has reaped the sleeping job, so wait before entering the relay.
type pairedIdle struct {
	gate             *wake.Gate
	record           recovery.Record
	link             *relay.Projects
	entered, release chan struct{}
}

func publishPair(t *testing.T, store *recovery.Store, starting recovery.Record, link *relay.Projects) *pairedIdle {
	t.Helper()
	g, err := wake.PublishStart(store, starting)
	if err != nil {
		t.Fatal(err)
	}
	ready := starting
	ready.Phase = recovery.Ready
	return &pairedIdle{g, ready, link, make(chan struct{}), make(chan struct{})}
}

func (p *pairedIdle) read(ctx context.Context, route relay.Route, token []byte) ([]byte, error) {
	var body []byte
	err := p.gate.Dispatch(ctx, func(ctx context.Context, r recovery.Record) error {
		if r != p.record || r.Project != route.Project || r.Generation != route.Generation || route.Service != 1 {
			return recovery.ErrStale
		}
		close(p.entered)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.release:
		}
		var err error
		body, err = p.link.Call(ctx, route, token)
		return err
	})
	return body, err
}

const pairedQuiet = 100 * time.Millisecond

func (p *pairedIdle) tick(t *testing.T, wantSleep bool) {
	t.Helper()
	if slept, err := p.gate.SleepIfIdle(pairedQuiet); err != nil || slept != wantSleep {
		t.Fatal("unexpected idle decision", p.record.Volume, slept, err)
	}
}

// Use the inventory adapter for real status reads during the quiet
// interval. A poll immediately before the tick must not postpone sleep.
func (p *pairedIdle) observe(t *testing.T, ctx context.Context, client *control.Client) {
	t.Helper()
	var inventory launchInventory
	poll := inventory.running(client)
	for range 3 {
		time.Sleep(pairedQuiet / 2)
		err := p.gate.Observe(ctx, func(ctx context.Context, r recovery.Record) error {
			if r != p.record {
				return recovery.ErrStale
			}
			return poll(ctx)
		})
		if err != nil {
			t.Fatal("paired inventory", err)
		}
	}
	if inventory.observations.Load() != 3 {
		t.Fatal("missing paired observations")
	}
}

// The peer can become idle after its own reply. A manual stop before
// teardown wins over a delayed request carrying that sleep record.
func (p *pairedIdle) stop(t *testing.T, store *recovery.Store) recovery.Record {
	t.Helper()
	time.Sleep(pairedQuiet)
	p.tick(t, true)
	asleep := p.record
	asleep.Phase = recovery.Sleeping
	if r, err := store.Load(asleep.Key); err != nil || r != asleep {
		t.Fatal("missing peer sleep", r, err)
	}
	if err := p.gate.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Wake(asleep); err != recovery.ErrStale {
		t.Fatal("late peer wake after manual stop", err)
	}
	stopped := p.record
	stopped.Phase = recovery.Stopped
	return stopped
}
