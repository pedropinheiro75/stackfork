//go:build enginevm

package apple

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
)

// The local response reports boot readiness. No HTTP request bytes
// or client-selected addresses travel over the control channel.
type readiness struct {
	admitted atomic.Uint32
	route    forward.Route
	proxy    http.Handler
	path     string
	started  time.Time
	pending  chan struct{}
	ready    chan struct{}
	results  chan int
}

func (g *readiness) serve(ctx context.Context, route forward.Route, c net.Conn) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	if route != g.route || c.SetDeadline(deadline) != nil {
		return
	}
	r, err := http.ReadRequest(bufio.NewReader(c))
	if err != nil {
		return
	}
	defer r.Body.Close()
	if r.Method != "GET" || r.Host != "api.localhost" || r.RequestURI != g.path || r.Body != http.NoBody {
		return
	}
	if g.admitted.Add(1) > 2 {
		return
	}
	select {
	case g.pending <- struct{}{}:
	case <-ctx.Done():
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-g.ready:
		fmt.Fprint(c, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
	}
}

func (g *readiness) get(ctx context.Context) int {
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, g.path, nil)
	req.Host = "api.localhost"
	w := httptest.NewRecorder()
	g.proxy.ServeHTTP(w, req)
	return w.Code
}

func (g *readiness) request(t *testing.T, ctx context.Context) {
	t.Helper()
	g.started = time.Now()
	for range 2 {
		go func() { g.results <- g.get(ctx) }()
	}
	for range 2 {
		select {
		case <-g.pending:
		case code := <-g.results:
			t.Fatalf("response before boot: %d", code)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}

func (g *readiness) confirm(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case code := <-g.results:
		t.Fatalf("response before readiness: %d", code)
	default:
	}
	close(g.ready)
	for range 2 {
		select {
		case code := <-g.results:
			if code != http.StatusNoContent {
				t.Fatal("unexpected status", code)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	t.Logf("generation %d, first request to both readiness replies %s", g.route.Generation, time.Since(g.started))
}

func TestColdReadiness(t *testing.T) {
	service := forward.Service{Project: [32]byte{1}, Slot: 1}
	port, err := forward.Reserve(service, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := port.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	h, err := proxy.HostHandler(8080, []proxy.Route{{Hostname: "api.localhost", Target: port.Address()}})
	if err != nil {
		t.Fatal(err)
	}
	for generation := uint64(1); generation <= 2; generation++ {
		g := &readiness{
			route: forward.Route{Service: service, Generation: generation},
			proxy: h, path: "/" + rand.Text(),
			pending: make(chan struct{}, 2), ready: make(chan struct{}), results: make(chan int, 2),
		}
		before, stop := context.WithTimeout(t.Context(), 3*time.Second)
		initial := g.get(before)
		stop()
		if initial != http.StatusBadGateway {
			t.Fatal("unpublished service answered", initial)
		}
		if err := port.Activate(g.route, g.serve); err != nil {
			t.Fatal(err)
		}
		runGuest(t, generation == 1, "", "", g)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		err := port.Retire(ctx, g.route)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		code := g.get(ctx)
		cancel()
		if code != http.StatusBadGateway {
			t.Fatal("unexpected offline status", code)
		}
	}
}
