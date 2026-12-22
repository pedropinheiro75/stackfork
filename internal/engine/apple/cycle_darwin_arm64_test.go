//go:build enginevm

package apple

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

func TestSharedWake(t *testing.T) { runCold(t, probe.SharedWake) }

type idleProbe struct {
	held, release chan struct{}
}

const quietInterval = 100 * time.Millisecond

// Keep observing the API while the supervisor checks for idle projects.
func (g *readiness) waitIdle(t *testing.T, ctx context.Context, client *control.Client) {
	t.Helper()
	start := time.Now()
	poll, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ticker := time.NewTicker(quietInterval / 5)
	defer ticker.Stop()
	for n := 1; ; n++ {
		select {
		case <-ticker.C:
		case <-poll.Done():
			t.Fatal("no idle decision", poll.Err())
		}
		if g.inventory != nil {
			g.inventory.read(t, poll, "json", http.StatusOK)
		} else if s, err := client.Status(poll); err != nil || s.Running != 2 || s.MemoryBytes == 0 {
			t.Fatal("missing live jobs before sleep", s, err)
		}
		slept, err := g.launch.gate.SleepIfIdle(quietInterval)
		if err != nil {
			t.Fatal(err)
		}
		if slept {
			t.Logf("slept after %d observations in %s", n, time.Since(start))
			g.checkRetiredLaunch(t, ctx)
			return
		}
	}
}

func (g *readiness) sharedWake(t *testing.T, ctx context.Context, client *control.Client) {
	t.Helper()
	c := g.connection.Load()
	peerRecord, peerRoute := g.pair.peer, g.pair.first
	peer := func() {
		t.Helper()
		if g.connection.Load() != c || g.pair.peer != peerRecord || g.pair.first != peerRoute || !c.boot.Allows(relayRoute(peerRoute)) {
			t.Fatal("changed peer during wake")
		}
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
	// Hold the application reply in the host handler. Its peer must
	// still answer, and a full quiet interval cannot retire the route.
	select {
	case <-g.idle.held:
	case code := <-g.results:
		t.Fatal("response finished before idle check", code)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	t.Logf("cold API reply at handler %s", time.Since(g.started))
	peer()
	select {
	case <-time.After(quietInterval):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if slept, err := g.launch.gate.SleepIfIdle(quietInterval); err != nil || slept {
		t.Fatal("idle decision during active response", slept, err)
	}
	status(2)
	close(g.idle.release)
	g.expectPrimary(t, ctx, http.StatusOK)
	g.launch.checkOne(t, ctx, nil)
	if g.inventory != nil {
		g.inventory.checkRunning(t, ctx, g, client)
	}
	g.waitIdle(t, ctx, client)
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
	if !g.retryInPlace {
		peer()
	}
	next := g.rearm(t, ctx, c)
	if code := next.get(ctx, next.hostname, g.probePath()); code != http.StatusBadGateway || next.admitted.Load() != 0 {
		t.Fatal("stale path reached replacement", code)
	}
	start := time.Now()
	if g.inventory != nil && len(g.written) != 32 {
		t.Fatal("missing acknowledged checkout token")
	}
	wakePath := next.beginWake(t, ctx, g.written)
	err := next.transition(ctx, "wake")
	if g.interruptWake {
		if err != errWakeInterrupted {
			t.Fatal("expected interrupted replacement", err)
		}
		status(1)
		next.checkStarting(t)
		l := next.launch
		l.gate.Interrupt()
		next.expectPrimary(t, ctx, http.StatusBadGateway)
		l.checkOne(t, ctx, context.Canceled)
		if l.served.Load() != 0 || l.gate.Ready(l.expected) != context.Canceled {
			t.Fatal("interrupted replacement served traffic")
		}
		g.inventory.checkRetired(t, ctx)
		// Even a successful process check must not publish this launch.
		view, err := dockerapi.LaunchView(g.inventory.plan, c.boot, relayRoute(next.route), l.gate, func(context.Context) error {
			t.Error("interrupted inventory queried the guest")
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		failed := launchInventory{plan: g.inventory.plan, view: view, id: g.inventory.id}
		failed.checkRetired(t, ctx)
		before := l.refused.Load()
		if code := next.get(ctx, next.hostname, wakePath); code != http.StatusBadGateway || l.refused.Load() != before+1 {
			t.Fatal("interrupted route admitted another request", code)
		}
		peer()
		// Keep the exact requests from the two generations. Only the
		// first one ever received a successful response.
		next.stalePaths = []string{g.path + g.written, wakePath}
		next.written, next.inventory = g.written, g.inventory
		if !g.retryInPlace {
			g.replacement = next
			peer()
			return
		}
		retry := next.retryWake(t, ctx, c)
		status(2)
		retry.checkStarting(t)
		peer()
		failed.checkRetired(t, ctx)
		next = retry
	} else if err != nil {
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
	if !g.retryInPlace {
		peer()
	}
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
	// Check the original peer once more after manual stop.
	peer()
	g.replacement = next
}

func (g *readiness) retryWake(t *testing.T, ctx context.Context, c *powerConn) *readiness {
	t.Helper()
	l := g.launch
	// The guest acknowledged the reap. Only this exact failed
	// reservation may return to sleep for one more admission.
	if err := g.primaryPort.Retire(ctx, g.route); err != nil {
		t.Fatal(err)
	}
	if _, err := l.store.Update(l.expected, recovery.Sleeping); err != nil {
		t.Fatal(err)
	}
	if _, err := l.store.Update(l.expected, recovery.Ready); err != recovery.ErrStale {
		t.Fatal("late readiness", err)
	}
	retry := g.rearm(t, ctx, c)
	for _, path := range g.stalePaths {
		if code := retry.get(ctx, retry.hostname, path); code != http.StatusBadGateway || retry.admitted.Load() != 0 {
			t.Fatal("old URL admitted on retry", code)
		}
	}
	retry.beginWake(t, ctx, g.written)
	if err := retry.transition(ctx, "wake"); err != nil {
		t.Fatal("retry wake", err)
	}

	return retry
}

func (g *readiness) beginWake(t *testing.T, ctx context.Context, value string) string {
	t.Helper()
	path := g.probePath()
	go func() { g.results <- g.getValue(ctx, g.hostname, path, value) }()
	select {
	case <-g.wake:
	case code := <-g.results:
		t.Fatal("wake request failed", code)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	g.checkStarting(t)
	return path
}

// Poll while the relay request is pending. Guest init requires a sample
// after reap before it can acknowledge the request. Sleep also needs a
// peer reply, so the caller waits for the acknowledgement separately.
func (g *readiness) retireJob(t *testing.T, ctx context.Context, client *control.Client, action string) <-chan error {
	t.Helper()
	return sampleRetirement(t, ctx, client, action, g.transition)
}

func sampleRetirement(t *testing.T, ctx context.Context, client *control.Client, action string, send func(context.Context, string) error) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- send(ctx, action) }()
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

var errWakeInterrupted = errors.New("API interrupted before readiness")

// Retry only after the old VM has exited. Compare the entire reservation
// before returning it to sleep so a manual stop cannot be overwritten.
func settleAfterExit(t *testing.T, dir string, failed, peer recovery.Record, stop bool) recovery.Record {
	t.Helper()
	s, err := recovery.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	if got, err := s.Load(peer.Key); err != nil || got != peer || got.Phase != recovery.Stopped {
		t.Fatal("peer was not stopped", got, err)
	}
	if got, err := s.Load(failed.Key); err != nil || got != failed || got.Phase != recovery.Starting {
		t.Fatal("lost failed launch", got, err)
	}
	// A delayed retry holds the record it read before the manual stop.
	var stopped recovery.Record
	if stop {
		stopped, err = s.Update(failed, recovery.Stopped)
		if err != nil {
			t.Fatal(err)
		}
	}
	sleep, err := s.Update(failed, recovery.Sleeping)
	if stop {
		if err != recovery.ErrStale {
			t.Fatal("retry overrode manual stop", err)
		}
	} else if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(failed, recovery.Ready); err != recovery.ErrStale {
		t.Fatal("accepted late readiness after exit", err)
	}
	if stop {
		return stopped
	}
	return sleep
}

func (g *readiness) transition(ctx context.Context, action string) error {
	route := relayRoute(g.route)
	return g.connection.Load().boot.Run(ctx, route, func(ctx context.Context) error {
		reply, err := g.pair.link.Call(ctx, route, []byte(action))
		if err != nil {
			return err
		}
		if action == "wake" && string(reply) == "interrupted" {
			return errWakeInterrupted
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

// The shared VM must still answer control requests after both jobs exit.
func (g *readiness) stopPeer(t *testing.T, ctx context.Context, client *control.Client) {
	t.Helper()
	g.retirePeer(t, ctx)
	visits := g.pair.visits.Load()
	if code := g.get(ctx, firstHost, g.probePath()); code != http.StatusBadGateway || visits == 0 || g.pair.visits.Load() != visits {
		t.Fatal("retired peer port accepted traffic", code, visits, g.pair.visits.Load())
	}
	route := relayRoute(g.pair.first)
	err := g.connection.Load().boot.Run(ctx, route, func(ctx context.Context) error {
		reply, err := g.pair.link.Call(ctx, route, []byte("stop"))
		if err != nil {
			return err
		}
		if string(reply) != "stop" {
			return relay.ErrProtocol
		}
		return nil
	})
	if err != nil {
		t.Fatal("peer stop failed", err)
	}
	status, err := client.Status(ctx)
	if err != nil || status.Running != 0 || status.MemoryBytes == 0 || status.MemoryBytes > 512<<20 {
		t.Fatal("unexpected status after both stops", status, err)
	}
	t.Logf("both jobs stopped, guest used %d bytes", status.MemoryBytes)
}
