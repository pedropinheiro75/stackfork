//go:build enginevm

package apple

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

const firstHost = "first.localhost"

func firstService() forward.Service { return forward.Service{Project: [32]byte{2}, Slot: 1} }

func relayRoute(r forward.Route) relay.Route {
	return relay.Route{Project: r.Project, Service: r.Slot, Generation: r.Generation}
}

type projectPair struct {
	peerReady atomic.Bool
	visits    atomic.Uint32
	peer      recovery.Record
	sleep     bool
	first     forward.Route
	port      *forward.Port
	link      *relay.Projects
}

func TestSharedProjects(t *testing.T) { runCold(t, probe.TwoProjects) }

func (g *readiness) startPair(t *testing.T, port *forward.Port) {
	t.Helper()
	first := forward.Route{Service: firstService(), Generation: probe.PeerGeneration(g.mode, g.route.Generation)}
	g.pair = &projectPair{first: first, port: port}
	if err := port.Activate(first, g.serve); err != nil {
		t.Fatal(err)
	}
	if g.route.Generation > 1 {
		stale := first
		stale.Generation--
		if err := port.Retire(t.Context(), stale); err != forward.ErrRoute {
			t.Fatal("accepted stale retirement", err)
		}
	}
}

// The surviving project can use its slot only after the host has
// retired the initiating project. The two modes reverse their roles.
func (g *readiness) serveProject(ctx context.Context, r forward.Route, c net.Conn, token string) {
	if probe.Retires(g.mode) {
		if r != g.pair.first {
			g.joinLaunch(ctx, c, token)
			return
		}
		if !g.pair.peerReady.CompareAndSwap(true, false) {
			return
		}
		saved, err := g.launch.store.Load(g.pair.peer.Key)
		if err != nil || saved != g.pair.peer {
			return
		}
	} else if r == g.pair.first {
		if !g.admitted.CompareAndSwap(0, 1) {
			return
		}
		close(g.wake)
	} else if !g.admitted.CompareAndSwap(2, 3) {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-g.ready:
	}
	body, err := g.pair.link.Call(ctx, relayRoute(r), []byte(token))
	if err == nil {
		fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
	}
}

func (g *readiness) confirmProjects(t *testing.T, ctx context.Context) {
	t.Helper()
	close(g.ready)
	select {
	case code := <-g.results:
		if code != http.StatusOK {
			t.Fatal("first project", code)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := g.pair.port.Retire(ctx, g.pair.first); err != nil {
		t.Fatal(err)
	}
	visits := g.pair.visits.Load()
	var token [16]byte
	rand.Read(token[:])
	path := g.path + hex.EncodeToString(token[:])
	if code := g.get(ctx, firstHost, path); code != http.StatusBadGateway {
		t.Fatal("retired project", code)
	}
	if visits == 0 || g.pair.visits.Load() != visits {
		t.Fatal("retired route admitted another connection")
	}
	g.admitted.Store(2)
	if code := g.get(ctx, "api.localhost", path); code != http.StatusOK {
		t.Fatal("surviving project", code)
	}
}
