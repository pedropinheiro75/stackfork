//go:build linux || darwin

package pgtrial

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/pgtrial/visithttp"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func counterPort(t *testing.T, id byte) (*forward.Port, forward.Route) {
	t.Helper()
	service := forward.Service{Project: [32]byte{id}, Slot: 1}
	p, err := forward.Reserve(service, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := p.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return p, forward.Route{Service: service, Generation: 1}
}

func postVisit(addr string) string {
	return "POST / HTTP/1.1\r\nHost: " + addr + "\r\nX-Stackfork-Visit: 1\r\nContent-Length: 0\r\n\r\n"
}

func sendVisit(t *testing.T, addr, request string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, request); err != nil {
		t.Fatal(err)
	}
	return conn
}

func checkVisitHTTP(t *testing.T, conn net.Conn, code int, want string) {
	t.Helper()
	defer conn.Close()
	in := bufio.NewReader(conn)
	res, err := http.ReadResponse(in, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != code || string(data) != want || !res.Close ||
		res.Header.Get("Cache-Control") != "no-store" || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("got %v %q %v", res, data, err)
	}
	// The port closes each connection after the handler returns.
	if _, err := in.ReadByte(); err != io.EOF {
		t.Fatal("missing connection close", err)
	}
}

func serveCounter(t *testing.T, id byte, count int, lost bool) (string, *visithttp.Session) {
	t.Helper()
	p, route := counterPort(t, id)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	a, b := net.Pipe()
	key := relay.NewKey()
	r := relay.Route{Project: route.Project, Generation: 1, Service: 1}
	host, err := relay.OpenSeries(a, relay.Host, r, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { host.Close() })
	guest, err := relay.OpenSeries(b, relay.Guest, r, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { guest.Close() })
	in, send := visitPipe(t)
	read, out := visitPipe(t)
	req, write := visitPipe(t)
	receive, res := visitPipe(t)
	db := visitFixture{fixture: fixture{t: t}, initial: "0\n"}
	if lost {
		db.fail = "lost commit"
	}
	for i := range count {
		db.receipts = append(db.receipts, fmt.Sprintf("committed|%d\n", i+1))
	}
	done := make(chan error, 3)
	go func() { done <- ServeVisitPipes(ctx, &db, true, req, res) }()
	go func() { done <- RunVisitApp(ctx, 0, in, out, write, receive) }()
	go func() { done <- ServeVisitAppRelay(ctx, guest, 0, send, read) }()
	client, err := OpenVisitClient(ctx, host, 0)
	if err != nil {
		t.Fatal(err)
	}
	handler, session, err := visithttp.New(p, route, 0, client.VisitJSON)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Activate(route, handler); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Retire(ctx, route); err != nil {
			t.Fatal(err)
		}
		if !lost {
			if err := client.Stop(ctx); err != nil {
				t.Fatal(err)
			}
		}
		for range 3 {
			select {
			case err := <-done:
				if (err != nil) != lost {
					t.Error("guest result", err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		if strings.Count(strings.Join(db.calls, " "), "insert") != count {
			t.Error(db.calls)
		}
	})
	return p.Address(), session
}

func TestVisitHTTP(t *testing.T) {
	a, _ := serveCounter(t, 1, 2, false)
	b, _ := serveCounter(t, 2, 1, false)
	good := postVisit(a)
	for _, edit := range [][2]string{
		{a, b}, {"POST", "GET"}, {"POST", "HEAD"}, {"POST", "OPTIONS"}, {"/ ", "/?x "}, {"HTTP/1.1", "HTTP/1.0"},
		{"Visit: 1", "Visit: 0"}, {"X-Stackfork-Visit: 1\r\n", ""}, {"Length: 0", "Length: 1"},
		{"Length: 0", "Length: 0\r\nX-Stackfork-Visit: 1"}, {"Length: 0", "Length: 0\r\nOrigin: null"},
		{"Content-Length: 0", "Transfer-Encoding: chunked"}, {"Length: 0", "Length: 0\r\nHost : wrong"},
		{"Length: 0", "Length: 0\r\nIdempotency-Key: replay"},
	} {
		checkVisitHTTP(t, sendVisit(t, a, strings.Replace(good, edit[0], edit[1], 1)), 400, "")
	}
	for i, addr := range []string{a, b, a} {
		checkVisitHTTP(t, sendVisit(t, addr, postVisit(addr)), 200, string(visitJSON(int64(1+i/2))))
	}
}

func TestVisitHTTPLostCommit(t *testing.T) {
	addr, session := serveCounter(t, 1, 1, true)
	checkVisitHTTP(t, sendVisit(t, addr, postVisit(addr)), 502, "")
	select {
	case <-session.Failed():
	default:
		t.Fatal("missing failure signal")
	}
	checkVisitHTTP(t, sendVisit(t, addr, postVisit(addr)), 503, "")
}

func TestVisitHTTPBusyAndRetire(t *testing.T) {
	p, route := counterPort(t, 1)
	entered := make(chan struct{})
	handler, session, err := visithttp.New(p, route, 0, func(ctx context.Context) ([]byte, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Activate(route, handler); err != nil {
		t.Fatal(err)
	}
	addr := p.Address()
	sendVisit(t, addr, postVisit(addr))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	checkVisitHTTP(t, sendVisit(t, addr, postVisit(addr)), 409, "")
	if err := p.Retire(ctx, route); err != nil {
		t.Fatal(err)
	}
	select {
	case <-session.Failed():
	default:
		t.Fatal("ignored cancellation")
	}
}

func TestVisitHTTPStaleReceipt(t *testing.T) {
	p, route := counterPort(t, 1)
	var calls int
	handler, session, err := visithttp.New(p, route, 3, func(context.Context) ([]byte, error) {
		calls++
		return visitJSON(3), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	stale := route
	stale.Generation++
	handler(t.Context(), stale, nil)
	if err := p.Activate(route, handler); err != nil {
		t.Fatal(err)
	}
	addr := p.Address()
	partial := "POST / HTTP/1.1\r\nHost: " + addr + "\r\nX-Stackfork-Visit: 1\r\nAccept: "
	checkVisitHTTP(t, sendVisit(t, addr, partial+strings.Repeat("x", 8192-len(partial))), 400, "")
	checkVisitHTTP(t, sendVisit(t, addr, postVisit(addr)), 502, "")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := p.Retire(ctx, route); err != nil {
		t.Fatal(err)
	}
	select {
	case <-session.Failed():
	default:
		t.Fatal("accepted stale count")
	}
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestVisitHTTPFullSession(t *testing.T) {
	addr, session := serveCounter(t, 1, VisitLimit, false)
	for i := 1; i <= VisitLimit; i++ {
		checkVisitHTTP(t, sendVisit(t, addr, postVisit(addr)), 200, string(visitJSON(int64(i))))
	}
	checkVisitHTTP(t, sendVisit(t, addr, postVisit(addr)), 503, "")
	if total, ok, err := session.RetireIfIdle(time.Hour); total != VisitLimit || !ok || err != nil {
		t.Fatal(total, ok, err)
	}
	select {
	case <-session.Failed():
		t.Fatal("healthy session marked uncertain")
	default:
	}
}

func TestVisitHTTPNextGeneration(t *testing.T) {
	p, route := counterPort(t, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	var prior int64
	for generation := 1; generation <= 2; generation++ {
		route.Generation = uint64(generation)
		handler, session, err := visithttp.New(p, route, prior, func(context.Context) ([]byte, error) {
			return visitJSON(int64(generation)), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if err = p.Activate(route, handler); err != nil {
			t.Fatal(err)
		}
		checkVisitHTTP(t, sendVisit(t, p.Address(), postVisit(p.Address())), 200, string(visitJSON(int64(generation))))
		total, ok, err := session.RetireIfIdle(0)
		if err != nil || !ok || total != int64(generation) {
			t.Fatal(total, ok, err)
		}
		checkVisitHTTP(t, sendVisit(t, p.Address(), postVisit(p.Address())), 503, "")
		if err = p.Retire(ctx, route); err != nil {
			t.Fatal(err)
		}
		prior = total
	}
}
