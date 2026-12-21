//go:build enginevm

package apple

import (
	"context"
	"crypto/rand"
	"net/http"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

func TestSharedWake(t *testing.T) { runCold(t, probe.SharedWake) }

func (g *readiness) sharedWake(t *testing.T, ctx context.Context, client *control.Client) {
	t.Helper()
	c := g.connection.Load()
	peer := func() {
		t.Helper()
		g.pair.peerReady.Store(true)
		if code := g.get(ctx, firstHost, g.probePath()); code != http.StatusOK {
			t.Fatal("peer failed", code)
		}
	}
	status := func(want uint32) {
		t.Helper()
		s, err := client.Status(ctx)
		if err != nil || s.Running != want || s.MemoryBytes == 0 || s.MemoryBytes > 512<<20 {
			t.Fatal("unexpected job count", s, err)
		}
		t.Logf("running %d, guest used %d bytes", s.Running, s.MemoryBytes)
	}
	g.expectPrimary(t, ctx, http.StatusOK)
	g.launch.checkOne(t, ctx, nil)
	t.Logf("cold API reply %s", time.Since(g.started))
	status(2)
	if g.inventory != nil {
		g.inventory.checkRunning(t, ctx, g, client)
	}
	peer()
	g.finishLaunch(t, ctx, true)
	if err := g.primaryPort.Retire(ctx, g.route); err != nil {
		t.Fatal(err)
	}
	// Guest init waits for the second peer reply before acknowledging sleep.
	sleeping := g.retireJob(t, ctx, client, "sleep")
	peer()
	if err := <-sleeping; err != nil {
		t.Fatal("sleep", err)
	}
	status(1)
	if g.inventory != nil {
		g.inventory.checkRetired(t, ctx)
	}
	peer()
	next := g.rearm(t, ctx, c)
	if code := next.get(ctx, next.hostname, g.probePath()); code != http.StatusBadGateway || next.admitted.Load() != 0 {
		t.Fatal("stale path reached replacement", code)
	}
	start := time.Now()
	if g.inventory != nil && len(g.written) != 32 {
		t.Fatal("missing acknowledged checkout token")
	}
	go func() { next.results <- next.getValue(ctx, next.hostname, next.probePath(), g.written) }()
	select {
	case <-next.wake:
	case code := <-next.results:
		t.Fatal("wake request failed", code)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	next.checkStarting(t)
	if err := next.transition(ctx, "wake"); err != nil {
		t.Fatal("wake", err)
	}
	status(2)
	next.checkReady(t)
	next.expectPrimary(t, ctx, http.StatusOK)
	next.launch.checkOne(t, ctx, nil)
	t.Logf("API reply after in-guest wake %s", time.Since(start))
	if g.inventory != nil {
		next.inventory = &launchInventory{plan: g.inventory.plan, previous: g.inventory}
		next.inventory.checkRunning(t, ctx, next, client)
	}
	peer()
	next.finishLaunch(t, ctx, false)
	if err := <-next.retireJob(t, ctx, client, "stop"); err != nil {
		t.Fatal("stop", err)
	}
	status(1)
	if next.inventory != nil {
		next.inventory.checkRetired(t, ctx)
	}
	if _, err := wake.Open(next.launch.store, next.launch.expected.Key, time.Second); err != recovery.ErrNotSleeping {
		t.Fatal("unexpected wake after manual stop", err)
	}
	// The caller checks the surviving route once more, then retires it.
	g.replacement = next
}

// Poll while the relay request is pending. Guest init requires a sample
// after reap before it can acknowledge the request. Sleep also needs a
// peer reply, so the caller waits for the acknowledgement separately.
func (g *readiness) retireJob(t *testing.T, ctx context.Context, client *control.Client, action string) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- g.transition(ctx, action) }()
	poll, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	start := time.Now()
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(action, "transition failed", err)
			}
			t.Fatal(action, "acknowledged before retirement sample")
		default:
		}
		s, err := client.Status(poll)
		if err != nil || s.MemoryBytes == 0 || s.MemoryBytes > 512<<20 || (s.Running != 1 && s.Running != 2) {
			t.Fatal(action, "invalid retirement status", s, err)
		}
		if s.Running == 1 {
			t.Logf("%s to first peer-only sample %s", action, time.Since(start))
			return done
		}
	}
}

func (g *readiness) transition(ctx context.Context, action string) error {
	route := relayRoute(g.route)
	return g.connection.Load().boot.Run(ctx, route, func(ctx context.Context) error {
		reply, err := g.pair.link.Call(ctx, route, []byte(action))
		if err != nil {
			return err
		}
		if string(reply) != action {
			return relay.ErrProtocol
		}
		return nil
	})
}

func (g *readiness) rearm(t *testing.T, ctx context.Context, c *powerConn) *readiness {
	t.Helper()
	l := g.launch
	gate, err := wake.Open(l.store, l.expected.Key, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gate.Interrupt)
	expected := l.expected
	expected.Generation++
	route := g.route
	route.Generation++
	next := &readiness{
		mode: g.mode, route: route, primaryPort: g.primaryPort, pair: g.pair,
		hostname: g.hostname, addr: g.addr, transport: g.transport, path: "/" + rand.Text() + "/",
		launch: &launch{store: l.store, gate: gate, expected: expected, completed: make(chan error, 1)},
		wake:   make(chan struct{}), pending: make(chan struct{}, 1), results: make(chan int, 1),
	}
	next.connection.Store(c)
	c.mu.Lock()
	c.interrupt = gate.Interrupt
	c.mu.Unlock()
	old := relayRoute(g.route)
	if err := c.boot.Advance(old, relayRoute(route)); err != nil {
		t.Fatal(err)
	}
	if err := c.boot.Run(ctx, old, func(context.Context) error { return nil }); err != session.ErrRetired {
		t.Fatal("stale session admission", err)
	}
	if _, err := g.pair.link.Call(ctx, old, []byte("wake")); err != relay.ErrProtocol {
		t.Fatal("stale relay admission", err)
	}
	if err := g.primaryPort.Activate(route, next.serve); err != nil {
		t.Fatal(err)
	}
	if err := g.primaryPort.Retire(ctx, g.route); err != forward.ErrRoute {
		t.Fatal("stale stop", err)
	}
	return next
}
