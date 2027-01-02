package visithttp

import (
	"bytes"
	"context"
	"errors"
	"math"
	"net"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
)

type testConn struct {
	net.Conn
	address  net.Addr
	request  *strings.Reader
	response bytes.Buffer
	block    chan struct{}
	release  chan struct{}
	writeErr error
}

func (c *testConn) LocalAddr() net.Addr           { return c.address }
func (c *testConn) SetDeadline(time.Time) error   { return nil }
func (c *testConn) Read(data []byte) (int, error) { return c.request.Read(data) }
func (c *testConn) Write(data []byte) (int, error) {
	if c.block != nil {
		close(c.block)
		<-c.release
	}
	if c.writeErr != nil {
		return 0, c.writeErr
	}
	return c.response.Write(data)
}
func (c *testConn) status(t *testing.T, want string) {
	t.Helper()
	line, err := c.response.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, "HTTP/1.1 "+want+" ") {
		t.Fatalf("want %s, got %q (%v)", want, line, err)
	}
}
func reserve(t *testing.T) (*forward.Port, forward.Route) {
	t.Helper()
	service := forward.Service{Project: [32]byte{1}, Slot: 1}
	port, err := forward.Reserve(service, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := port.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return port, forward.Route{Service: service, Generation: 1}
}
func post(t *testing.T, p *forward.Port) *testConn {
	t.Helper()
	address, err := net.ResolveTCPAddr("tcp4", p.Address())
	if err != nil {
		t.Fatal(err)
	}
	return &testConn{address: address, request: strings.NewReader("POST / HTTP/1.1\r\nHost: " + p.Address() + "\r\nUser-Agent: curl/8\r\nAccept: */*\r\nX-Stackfork-Visit: 1\r\n\r\n")}
}

func blockReply(t *testing.T, handler forward.Handler, route forward.Route, c *testConn) func() {
	t.Helper()
	c.block = make(chan struct{})
	c.release = make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); handler(t.Context(), route, c) }()
	finish := func() { close(c.release); <-done }
	select {
	case <-c.block:
		return finish
	case <-done:
		t.Fatal("missing write")
	case <-time.After(3 * time.Second):
		close(c.release)
		t.Fatal("write timeout")
	}
	return nil
}

func TestVisitHTTPFailureDuringReply(t *testing.T) {
	p, route := reserve(t)
	calls := 0
	handler, _, err := New(p, route, 0, func(context.Context) ([]byte, error) { calls++; return nil, errors.New("failed visit") })
	if err != nil {
		t.Fatal(err)
	}
	first := post(t, p)
	finish := blockReply(t, handler, route, first)
	next := post(t, p)
	handler(t.Context(), route, next)
	finish()
	first.status(t, "502")
	next.status(t, "503")
	if calls != 1 {
		t.Fatal("visit repeated")
	}
}

func TestVisitHTTPIdleAfterReply(t *testing.T) {
	p, route := reserve(t)
	// Use a synthetic connection so the test controls the entire quiet interval.
	first := post(t, p)
	late := post(t, p)
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		handler, session, err := New(p, route, 3, func(context.Context) ([]byte, error) {
			calls++
			return []byte(`{"visits":4}`), nil
		})
		if err != nil {
			t.Fatal(err)
		}
		finish := blockReply(t, handler, route, first)
		time.Sleep(time.Minute)
		total, retired, err := session.RetireIfIdle(0)
		finish()
		if total != 0 || retired || err != nil {
			t.Fatal("retired during write", total, retired, err)
		}
		first.status(t, "200")
		if _, ok, err := session.RetireIfIdle(time.Second); ok || err != nil {
			t.Fatal("idle included write time", err)
		}
		time.Sleep(time.Second)
		if n, ok, err := session.RetireIfIdle(time.Second); n != 4 || !ok || err != nil {
			t.Fatal(n, ok, err)
		}
		handler(t.Context(), route, late)
		late.status(t, "503")
		if calls != 1 {
			t.Fatal(calls)
		}
		if n, ok, err := session.RetireIfIdle(time.Hour); n != 4 || !ok || err != nil {
			t.Fatal(n, ok, err)
		}
	})
}

func TestVisitHTTPWriteFailure(t *testing.T) {
	p, route := reserve(t)
	handler, session, err := New(p, route, 3, func(context.Context) ([]byte, error) {
		return []byte(`{"visits":4}`), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c := post(t, p)
	c.writeErr = net.ErrClosed
	handler(t.Context(), route, c)
	select {
	case <-session.Failed():
	default:
		t.Fatal("missing failure signal")
	}
	if n, ok, err := session.RetireIfIdle(0); n != 0 || ok || err == nil {
		t.Fatal("published after lost reply", n, ok, err)
	}
}

func TestVisitHTTPCounterFull(t *testing.T) {
	p, route := reserve(t)
	handler, session, err := New(p, route, math.MaxInt64, func(context.Context) ([]byte, error) { t.Fatal("overflow"); return nil, nil })
	if err != nil {
		t.Fatal(err)
	}
	c := post(t, p)
	handler(t.Context(), route, c)
	c.status(t, "503")
	if n, ok, err := session.RetireIfIdle(time.Hour); n != math.MaxInt64 || !ok || err != nil {
		t.Fatal(n, ok, err)
	}
}
