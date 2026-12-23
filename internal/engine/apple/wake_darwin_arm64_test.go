//go:build enginevm

package apple

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

// The host owns this test journal. The diskless guest gets only the
// reserved generation, never a filesystem path or project selector.
type launch struct {
	store     *recovery.Store
	gate      *wake.Gate
	expected  recovery.Record
	trigger   string // Published by closing the wake channel.
	refused   atomic.Uint32
	served    atomic.Uint32
	completed chan error
}

func newJournal(t *testing.T, project [32]byte) (string, recovery.Record, recovery.Record) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s, err := recovery.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	peer, err := s.Create(recovery.Key{Project: firstService().Project, Volume: 2})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Create(recovery.Key{Project: project, Volume: 1})
	if err != nil {
		t.Fatal(err)
	}
	r, err = s.Update(r, recovery.Starting)
	if err != nil {
		t.Fatal(err)
	}
	r, err = s.Update(r, recovery.Sleeping)
	if err != nil {
		t.Fatal(err)
	}
	return dir, r, peer
}

func reopen(t *testing.T, dir string, project, peer recovery.Record) *recovery.Store {
	t.Helper()
	s, err := recovery.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Error(err)
		}
	})
	for _, want := range []recovery.Record{project, peer} {
		got, err := s.Recover(want.Key)
		if err != nil || got != want {
			t.Fatal("unexpected recovered record", got, err)
		}
		if want.Phase == recovery.Stopped {
			if _, err := wake.Open(s, want.Key, time.Second); err != recovery.ErrNotSleeping {
				t.Fatal("manual stop ignored", err)
			}
		}
	}
	return s
}

func (g *readiness) prepareLaunch(t *testing.T, dir string, sleep, peer recovery.Record) {
	s := reopen(t, dir, sleep, peer)
	gate, err := wake.Open(s, sleep.Key, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	expected := sleep
	expected.Generation++
	expected.Phase = recovery.Starting
	g.route.Generation = expected.Generation
	// Leave space for every admitted handler to exit even if the test aborts.
	capacity := 2
	if g.warmProbe {
		capacity = int(g.seriesRequests())
	} else if probe.Series(g.mode) {
		capacity = 3
	}
	g.launch = &launch{store: s, gate: gate, expected: expected, completed: make(chan error, capacity)}
	t.Cleanup(func() {
		select {
		case <-gate.Done():
		default:
			if err := gate.Stop(); err != nil {
				t.Error(err)
			}
		}
	})
}

func (g *readiness) joinLaunch(ctx context.Context, c net.Conn, token string) {
	l := g.launch
	r, first, err := l.gate.Join(ctx)
	if err != nil {
		if err == context.Canceled && ctx.Err() == nil {
			l.refused.Add(1)
		}
		return
	}
	if (g.mode == probe.StopProject || g.mode == probe.SharedWake) && !first {
		return
	}
	// Each successive request must join the same ready launch.
	serial := g.warmProbe || probe.Series(g.mode)
	expected := l.expected
	if serial && !first {
		expected.Phase = recovery.Ready
	}
	if r != expected || r.Project != g.route.Project || r.Generation != g.route.Generation {
		return
	}
	id := g.admitted.Add(1)
	if g.warmProbe && (!first || g.readWake) {
		if id > g.seriesRequests() {
			return
		}
		id = 2
	} else if probe.Series(g.mode) {
		if id > 3 {
			return
		}
	} else if id > 2 {
		return
	}
	if first {
		l.trigger = token
		close(g.wake)
	}
	if !serial || first {
		select {
		case g.pending <- struct{}{}:
		case <-ctx.Done():
			return
		}
	}
	// An admission error closes the upstream without a reply. The proxy
	// reports 502 to the caller.
	serve := func(ctx context.Context, ready recovery.Record, link *relay.Link) error {
		want := l.expected
		want.Phase = recovery.Ready
		if ready != want {
			return recovery.ErrStale
		}
		if g.mode == probe.StopProject {
			return g.holdResponse(ctx, token)
		}
		// Observe the live API before either request can trigger its loss.
		if g.loseAPI {
			select {
			case <-g.ready:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		l.served.Add(1)
		var body []byte
		var err error
		if probe.Shared(g.mode) {
			body, err = g.pair.link.Call(ctx, relayRoute(g.route), []byte(token))
		} else {
			body, err = link.Call(ctx, byte(id), []byte(token))
		}
		if err != nil {
			return err
		}
		if g.idle != nil {
			close(g.idle.held)
			select {
			case <-g.idle.release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		_, err = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
		return err
	}
	if probe.Shared(g.mode) {
		l.completed <- l.gate.Dispatch(ctx, func(ctx context.Context, ready recovery.Record) error { return serve(ctx, ready, nil) })
	} else {
		l.completed <- l.gate.DispatchService(ctx, serve)
	}
}

func (g *readiness) finishLaunch(t *testing.T, ctx context.Context, sleep bool) {
	t.Helper()
	l := g.launch
	var err error
	if sleep {
		err = l.gate.Sleep()
	} else {
		err = l.gate.Stop()
	}
	if err != nil {
		t.Fatal(err)
	}
	g.checkRetiredLaunch(t, ctx)
}

func (g *readiness) checkRetiredLaunch(t *testing.T, ctx context.Context) {
	t.Helper()
	l := g.launch
	select {
	case <-l.gate.Done():
	default:
		t.Fatal("retired gate is still active")
	}
	if err := l.gate.Ready(l.expected); err != context.Canceled {
		t.Fatal("accepted late readiness", err)
	}
	// The port is still active. Require refusal by the journal gate.
	path := g.wakePath
	if path == "" {
		path = g.path + strings.Repeat("0", 32)
	}
	before := l.refused.Load()
	if code := g.get(ctx, g.hostname, path); code != http.StatusBadGateway || l.refused.Load() != before+1 {
		t.Fatal("expected refusal by retired gate, got HTTP", code)
	}
}

const stopPending byte = 255 // Host only. Never pack this mode for the guest.

func TestStopPendingWake(t *testing.T) { runCold(t, stopPending) }

func (g *readiness) stopPending(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	g.request(t, ctx)
	g.waitPending(t, ctx)
	g.claimLaunch(t, ctx)
	g.finishLaunch(t, ctx, false)
	for range 2 {
		select {
		case code := <-g.results:
			if code != http.StatusBadGateway {
				t.Fatal("stopped request", code)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	g.launch.checkDispatch(t, ctx, context.Canceled)
	if g.launch.served.Load() != 0 {
		t.Fatal("dispatched cancelled request")
	}
}

func (l *launch) checkDispatch(t *testing.T, ctx context.Context, want error) {
	t.Helper()
	for range 2 {
		l.checkOne(t, ctx, want)
	}
}

func (l *launch) checkOne(t *testing.T, ctx context.Context, want error) {
	t.Helper()
	select {
	case err := <-l.completed:
		if err != want {
			t.Fatalf("dispatch returned %v, want %v", err, want)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func (g *readiness) claimLaunch(t *testing.T, ctx context.Context) {
	t.Helper()
	r, err := g.launch.gate.Claim(ctx)
	if err != nil || r != g.launch.expected {
		t.Fatal("unexpected guest launch claim", r, err)
	}
}

func (g *readiness) checkStarting(t *testing.T) {
	l := g.launch
	saved, err := l.store.Load(l.expected.Key)
	if err != nil || saved != l.expected || l.served.Load() != 0 {
		t.Fatal("expected one durable launch before readiness", saved, err)
	}
	select {
	case <-l.gate.Done():
		t.Fatal("launch cancelled")
	default:
	}
}

func (g *readiness) checkReady(t *testing.T) {
	l := g.launch
	g.checkStarting(t)
	old := l.expected
	old.Generation--
	if err := l.gate.Ready(old); err != recovery.ErrStale {
		t.Fatal("stale launch accepted", err)
	}
	if err := l.gate.Ready(l.expected); err != nil {
		t.Fatal(err)
	}
}

func journalMode(mode byte) bool {
	return mode == probe.Normal || mode == stopPending || probe.Retires(mode)
}
