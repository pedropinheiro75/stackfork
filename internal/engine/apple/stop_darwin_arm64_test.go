//go:build enginevm

package apple

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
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

func (g *readiness) stopResponse(t *testing.T, ctx context.Context) {
	t.Helper()
	l, p := g.launch, g.pair
	peer, err := l.store.Update(p.peer, recovery.Ready)
	if err != nil {
		t.Fatal(err)
	}
	p.peer = peer
	g.checkReady(t)
	close(g.ready)
	select {
	case <-g.accepted:
	case code := <-g.results:
		t.Fatal("response ended before retirement", code)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	g.finishLaunch(t, ctx, p.sleep)
	select {
	case err := <-l.completed:
		if err != context.Canceled {
			t.Fatal("expected cancellation", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case code := <-g.results:
		if code != http.StatusBadGateway {
			t.Fatal("unexpected primary response", code)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// The guest will not serve the peer until the first HTTP handler
	// observes cancellation. The relay and control link must stay open.
	g.admitted.Store(2)
	if code := g.get(ctx, firstHost, g.path+strings.Repeat("a", 32)); code != http.StatusOK {
		t.Fatal("surviving project", code)
	}
	if _, err := l.store.Update(peer, recovery.Stopped); err != nil {
		t.Fatal(err)
	}
	if err := p.port.Retire(ctx, p.first); err != nil {
		t.Fatal(err)
	}
}
