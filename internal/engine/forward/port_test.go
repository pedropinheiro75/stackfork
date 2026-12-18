package forward

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/proxy"
)

var first = Route{Service{Project: [32]byte{1}, Slot: 1}, 1}

func reserve(t *testing.T, s Service) *Port {
	t.Helper()
	p, err := Reserve(s, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := p.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return p
}

func connect(t *testing.T, p *Port) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp4", p.Address(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	if err := c.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return c
}

func rejected(t *testing.T, c net.Conn) {
	t.Helper()
	var b [1]byte
	if n, err := c.Read(b[:]); n != 0 || err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("connection was not rejected", n, err)
	} else if e, ok := err.(net.Error); ok && e.Timeout() {
		t.Fatal(err)
	}
}

func TestReservation(t *testing.T) {
	p := reserve(t, first.Service)
	host, port, err := net.SplitHostPort(p.Address())
	if err != nil || host != "127.0.0.1" {
		t.Fatal(p.Address())
	}
	n, err := strconv.Atoi(port)
	if err != nil || n == 0 {
		t.Fatal(port)
	}
	for _, bad := range []int{-1, 65536, n} {
		if other, err := Reserve(first.Service, bad); err == nil {
			other.Close(t.Context())
			t.Fatal("accepted", bad)
		}
	}
	rejected(t, connect(t, p))
	serve := func(context.Context, Route, net.Conn) {}
	for _, r := range []Route{{first.Service, 0}, {Service{Project: [32]byte{2}, Slot: 1}, 1}, {Service{Project: first.Project, Slot: 2}, 1}} {
		if err := p.Activate(r, serve); !errors.Is(err, ErrRoute) {
			t.Fatal(err)
		}
	}
	if err := p.Activate(first, nil); !errors.Is(err, ErrRoute) {
		t.Fatal(err)
	}
	if err := p.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := p.Activate(first, serve); !errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
}

func TestRetireDuringSetup(t *testing.T) {
	p := reserve(t, first.Service)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	finish := func() { once.Do(func() { close(release) }) }
	defer finish()
	if err := p.Activate(first, func(ctx context.Context, _ Route, _ net.Conn) {
		close(started)
		<-ctx.Done()
		<-release
	}); err != nil {
		t.Fatal(err)
	}
	c := connect(t, p)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no handler")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.Retire(ctx, first); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	rejected(t, c)
	next := Route{first.Service, 2}
	serve := func(_ context.Context, r Route, c net.Conn) { fmt.Fprint(c, r.Generation) }
	if err := p.Activate(next, serve); !errors.Is(err, ErrBusy) {
		t.Fatal(err)
	}
	finish()
	if err := p.Retire(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if err := p.Activate(first, serve); !errors.Is(err, ErrRoute) {
		t.Fatal(err)
	}
	if err := p.Activate(next, serve); err != nil {
		t.Fatal(err)
	}
	if err := p.Retire(t.Context(), first); !errors.Is(err, ErrRoute) {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(connect(t, p)); err != nil || string(b) != "2" {
		t.Fatal(b, err)
	}
}

func TestProxyReconnect(t *testing.T) {
	a, b := reserve(t, first.Service), reserve(t, Service{Project: [32]byte{2}, Slot: 1})
	var calls atomic.Int32
	serve := func(ctx context.Context, r Route, c net.Conn) {
		req, err := http.ReadRequest(bufio.NewReader(c))
		if err != nil {
			return
		}
		defer req.Body.Close()
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return
		}
		if req.Method == "POST" {
			if string(body) != "one write" {
				t.Error("wrong body")
			}
			calls.Add(1)
			return // Disconnect after consuming the write.
		}
		fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n%d/%d", r.Project[0], r.Generation)
	}
	if err := a.Activate(first, serve); err != nil {
		t.Fatal(err)
	}
	if err := b.Activate(Route{b.service, 1}, serve); err != nil {
		t.Fatal(err)
	}
	h, err := proxy.HostHandler(8080, []proxy.Route{{Hostname: "a.localhost", Target: a.Address()}, {Hostname: "b.localhost", Target: b.Address()}})
	if err != nil {
		t.Fatal(err)
	}
	request := func(name, method string, code int, want string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		req := httptest.NewRequestWithContext(ctx, method, "/", strings.NewReader("one write"))
		req.Host = name + ".localhost"
		req.Header.Set("X-Stackfork-Project", "sf-other")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != code || w.Body.String() != want {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	request("a", "GET", 200, "1/1")
	request("a", "POST", 502, "")
	if err := a.Retire(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	request("a", "GET", 502, "")
	request("b", "GET", 200, "2/1")
	if err := a.Activate(Route{first.Service, 2}, serve); err != nil {
		t.Fatal(err)
	}
	request("a", "GET", 200, "1/2")
	if calls.Load() != 1 {
		t.Fatal("writes", calls.Load())
	}
}

func TestStreamLimitAndShutdown(t *testing.T) {
	p := reserve(t, first.Service)
	started := make(chan struct{}, maxStreams)
	if err := p.Activate(first, func(_ context.Context, _ Route, c net.Conn) {
		started <- struct{}{}
		io.Copy(io.Discard, c)
	}); err != nil {
		t.Fatal(err)
	}
	for range maxStreams {
		connect(t, p)
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("missing stream")
		}
	}
	rejected(t, connect(t, p))
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			if err := p.Close(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
}

type faultListener struct {
	net.Listener
	calls int
	fail  chan error
}

func (l *faultListener) Accept() (net.Conn, error) {
	l.calls++
	switch l.calls {
	case 1:
		return nil, transientError{}
	case 2:
		return l.Listener.Accept()
	default:
		err, ok := <-l.fail
		if !ok {
			return nil, net.ErrClosed
		}
		return nil, err
	}
}

type transientError struct{}

func (transientError) Error() string   { return "temporary accept error" }
func (transientError) Timeout() bool   { return false }
func (transientError) Temporary() bool { return true }

func TestListenerFailure(t *testing.T) {
	ln, err := proxy.ListenLoopback(0)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	faults := make(chan error, 1)
	defer close(faults)
	p := &Port{service: first.Service, listener: &faultListener{Listener: ln, fail: faults}, stopped: make(chan struct{})}
	if err := p.Activate(first, func(ctx context.Context, _ Route, c net.Conn) {
		c.Write([]byte{1})
		<-ctx.Done()
	}); err != nil {
		t.Fatal(err)
	}
	go p.accept()
	c := connect(t, p)
	var b [1]byte
	if _, err := io.ReadFull(c, b[:]); err != nil || b[0] != 1 {
		t.Fatal("did not recover", err)
	}
	fatal := errors.New("unrecoverable accept error")
	faults <- fatal
	select {
	case <-p.stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("listener still running")
	}
	if err := p.Wait(); !errors.Is(err, fatal) {
		t.Fatal(err)
	}
	rejected(t, c)
	if conn, err := net.DialTimeout("tcp4", p.Address(), time.Second); err == nil {
		conn.Close()
		t.Fatal("abandoned listener is still bound")
	}
	if err := p.Close(t.Context()); !errors.Is(err, fatal) {
		t.Fatal(err)
	}
}
