//go:build enginevm

package apple

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func TestStopSharedResponse(t *testing.T) { runCold(t, probe.StopProject) }

func (g *readiness) startPeer(t *testing.T, peer recovery.Record, sleep bool) {
	t.Helper()
	r, err := g.launch.store.Update(peer, recovery.Starting)
	if err != nil || r.Project != g.pair.first.Project || r.Generation != g.pair.first.Generation {
		t.Fatal("unexpected peer reservation", r, err)
	}
	g.pair.peer = r
	g.pair.sleep = sleep
}

// Hold the upstream response until completion. No partial HTTP reply
// may escape through the proxy when the primary retires.
func (g *readiness) holdResponse(ctx context.Context, token string) error {
	return g.pair.link.Exchange(ctx, relayRoute(g.route), []byte(token), func(ctx context.Context, s *relay.Stream) error {
		if err := s.Finish(); err != nil {
			return err
		}
		return s.Receive(func(p []byte) error {
			if string(p) != "part" || !g.launch.served.CompareAndSwap(0, 1) {
				return relay.ErrProtocol
			}
			close(g.accepted)
			return nil
		})
	})
}

func (g *readiness) stopResponse(t *testing.T, ctx context.Context, client *control.Client) {
	t.Helper()
	l, p := g.launch, g.pair
	peer, err := l.store.Update(p.peer, recovery.Ready)
	if err != nil {
		t.Fatal(err)
	}
	p.peer = peer
	g.checkReady(t)
	close(g.ready)
	if g.mode == probe.SharedWake {
		g.sharedWake(t, ctx, client)
	} else if probe.Series(g.mode) {
		g.retireSeries(t, ctx, client)
	} else {
		select {
		case <-g.accepted:
		case code := <-g.results:
			t.Fatal("response ended before retirement", code)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		g.finishLaunch(t, ctx, p.sleep)
		l.checkOne(t, ctx, context.Canceled)
		g.expectPrimary(t, ctx, http.StatusBadGateway)
	}

	// The last peer request must succeed after primary retirement.
	p.peerReady.Store(true)
	if code := g.get(ctx, firstHost, g.path+strings.Repeat("a", 32)); code != http.StatusOK {
		t.Fatal("surviving project", code)
	}
	if g.mode != probe.SharedWake {
		g.retirePeer(t, ctx)
	}
}

func (g *readiness) retirePeer(t *testing.T, ctx context.Context) {
	t.Helper()
	p := g.pair
	if _, err := g.launch.store.Update(p.peer, recovery.Stopped); err != nil {
		t.Fatal(err)
	}
	if err := p.port.Retire(ctx, p.first); err != nil {
		t.Fatal(err)
	}
}

func TestRetireProjectSeries(t *testing.T) { runCold(t, probe.SleepSeries) }

func (g *readiness) expectPrimary(t *testing.T, ctx context.Context, want int) {
	t.Helper()
	select {
	case code := <-g.results:
		if code != want {
			t.Fatalf("primary returned %d, want %d", code, want)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func (g *readiness) retireSeries(t *testing.T, ctx context.Context, client *control.Client) {
	t.Helper()
	l, link := g.launch, g.pair.link
	route := relayRoute(g.route)
	g.expectPrimary(t, ctx, http.StatusOK)
	l.checkOne(t, ctx, nil)
	stale := route
	stale.Generation--
	if err := link.RetireSeries(ctx, stale); err != relay.ErrProtocol {
		t.Fatal("stale retirement", err)
	}
	if g.pair.sleep {
		checkIdleGap(t, ctx, client)
	}
	if code := g.get(ctx, g.hostname, g.probePath()); code != http.StatusOK {
		t.Fatal("second API reply", code)
	}
	l.checkOne(t, ctx, nil)
	if code := g.get(ctx, firstHost, g.probePath()); code != http.StatusBadGateway {
		t.Fatal("premature peer admission", code)
	}
	if g.pair.sleep {
		g.finishLaunch(t, ctx, true)
		if err := link.RetireSeries(ctx, route); err != nil {
			t.Fatal(err)
		}
	} else {
		go func() { g.results <- g.get(ctx, g.hostname, g.probePath()) }()
		// The guest delays this status until it has read the partial body.
		if status, err := client.Status(ctx); err != nil || status.Running != 2 || l.served.Load() != 3 {
			t.Fatal("missing active response", status, err)
		}
		g.finishLaunch(t, ctx, false)
		l.checkOne(t, ctx, context.Canceled)
		g.expectPrimary(t, ctx, http.StatusBadGateway)
	}
	if _, err := link.Call(ctx, route, []byte(strings.Repeat("0", 32))); err != relay.ErrProtocol {
		t.Fatal("retired series accepted work", err)
	}
}
