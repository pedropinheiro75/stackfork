package session

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

var a = relay.Route{Project: [32]byte{1}, Generation: 7, Service: 1}
var b = relay.Route{Project: [32]byte{2}, Generation: 2, Service: 1}

type closeFunc func() error

func (f closeFunc) Close() error { return f() }

var nop = closeFunc(func() error { return nil })

func begin(t *testing.T, h *Host, wire io.Closer, routes ...relay.Route) *Boot {
	t.Helper()
	s, err := h.Begin(wire, routes...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRetirement(t *testing.T) {
	var h Host
	var closed atomic.Int32
	wire := closeFunc(func() error { closed.Add(1); return nil })
	routes := []relay.Route{a, b}
	s := begin(t, &h, wire, routes...)
	routes[1] = a
	if !s.Allows(b) {
		t.Fatal("caller changed table")
	}
	entered, release := make(chan struct{}), make(chan struct{})
	result := make(chan error, 1)
	go func() {
		result <- s.Run(t.Context(), a, func(ctx context.Context) error {
			close(entered)
			<-ctx.Done()
			<-release
			return nil
		})
	}()
	<-entered
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Retire(ctx); err != context.Canceled {
		t.Fatal(err)
	}
	if s.Allows(a) || s.Allows(b) {
		t.Fatal("old grant")
	}
	if _, err := h.Begin(wire, b); err != ErrBusy {
		t.Fatal(err)
	}
	close(release)
	if err := <-result; err != ErrRetired {
		t.Fatal("late reply", err)
	}
	if err := s.Retire(t.Context()); err != nil || closed.Load() != 1 {
		t.Fatal(err, closed.Load())
	}
	// Replace the table with the same route identity from an older backup.
	older := a
	older.Generation--
	next := begin(t, &h, wire, older)
	if s.Allows(older) || next.Allows(a) || next.Allows(b) {
		t.Fatal("foreign grant")
	}
	if err := s.Retire(ctx); err != nil || !next.Allows(older) {
		t.Fatal("late retirement", err)
	}
	if err := next.Retire(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestSuspend(t *testing.T) {
	var h Host
	s := begin(t, &h, nop, a)
	p := h.Suspend()
	if err := s.Retire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Begin(nop, b); err != ErrBusy {
		t.Fatal("launched during suspend", err)
	}
	newer := h.Suspend()
	if err := p.Resume(t.Context()); err != ErrRetired {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := newer.Resume(canceled); err != context.Canceled {
		t.Fatal(err)
	}
	if _, err := h.Begin(nop, b); err != ErrBusy {
		t.Fatal(err)
	}
	if err := newer.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	next := begin(t, &h, nop, a)
	if err := p.Resume(t.Context()); err != ErrRetired {
		t.Fatal(err)
	}
	if err := s.Run(t.Context(), a, func(context.Context) error { t.Fatal("late call"); return nil }); err != ErrRetired {
		t.Fatal(err)
	}
	if !next.Allows(a) || s.Allows(a) {
		t.Fatal("stale boot")
	}
	if err := next.Retire(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestRejectedTable(t *testing.T) {
	var h Host
	for _, routes := range [][]relay.Route{nil, {a, a}, {a, b, a}, {{}}, {{Project: a.Project, Generation: 1}}, {{Project: a.Project, Service: 1}}} {
		if _, err := h.Begin(nop, routes...); err != relay.ErrProtocol {
			t.Fatal("invalid table", routes, err)
		}
	}
	if _, err := h.Begin(nil, a); err != relay.ErrProtocol {
		t.Fatal(err)
	}
	s := begin(t, &h, nop, a)
	wrong := a
	wrong.Service++
	if s.Allows(wrong) {
		t.Fatal("wrong service")
	}
	if err := s.Run(t.Context(), b, func(context.Context) error { t.Fatal("wrong project"); return nil }); err != ErrRetired {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Run(ctx, a, func(context.Context) error { t.Fatal("canceled"); return nil }); err != context.Canceled {
		t.Fatal(err)
	}
	if err := s.Run(t.Context(), a, func(context.Context) error { return io.EOF }); err != io.EOF {
		t.Fatal(err)
	}
	if err := s.Retire(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestFailedClose(t *testing.T) {
	var h Host
	release := make(chan struct{})
	s := begin(t, &h, closeFunc(func() error { <-release; return io.ErrClosedPipe }), a)
	p := h.Suspend()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.Resume(ctx); err != context.Canceled || s.Allows(a) {
		t.Fatal(err)
	}
	close(release)
	if err := p.Resume(t.Context()); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if _, err := h.Begin(nop, b); err != ErrBusy {
		t.Fatal(err)
	}
}

func TestLostReply(t *testing.T) {
	var h Host
	x, y := net.Pipe()
	defer y.Close()
	s := begin(t, &h, x, a)
	result := make(chan error, 1)
	go func() {
		result <- s.Run(t.Context(), a, func(context.Context) error {
			if _, err := x.Write([]byte("x")); err != nil {
				return err
			}
			_, err := x.Read(make([]byte, 1))
			return err
		})
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := y.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(y, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	p := h.Suspend()
	if err := p.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; err != ErrRetired {
		t.Fatal(err)
	}
}

func TestConcurrentRetirement(t *testing.T) {
	var h Host
	var closes atomic.Int32
	s := begin(t, &h, closeFunc(func() error { closes.Add(1); return nil }), a, b)
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			err := s.Run(t.Context(), b, func(context.Context) error { return nil })
			if err != nil && err != ErrRetired {
				t.Error(err)
			}
		})
		wg.Go(func() {
			if err := s.Retire(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if closes.Load() != 1 {
		t.Fatal("close count", closes.Load())
	}
}

func TestAdvance(t *testing.T) {
	var h Host
	s := begin(t, &h, nop, a, b)
	next := a
	next.Generation++
	if err := s.Run(t.Context(), b, func(ctx context.Context) error {
		if err := s.Run(ctx, a, func(context.Context) error {
			if s.Advance(a, next) != ErrBusy {
				t.Fatal("advanced during request")
			}
			return nil
		}); err != nil {
			return err
		}
		for _, bad := range []relay.Route{a, b, {}, {Project: a.Project, Service: a.Service, Generation: next.Generation + 1}, {Project: a.Project, Service: 2, Generation: next.Generation}} {
			if s.Advance(a, bad) == nil {
				t.Fatal("accepted invalid replacement", bad)
			}
		}
		return s.Advance(a, next)
	}); err != nil {
		t.Fatal(err)
	}
	if !s.Allows(next) || !s.Allows(b) || s.Allows(a) || s.Advance(a, next) != ErrRetired {
		t.Fatal("unexpected route table")
	}
	if err := s.Run(t.Context(), a, func(context.Context) error { t.Fatal("ran stale operation"); return nil }); err != ErrRetired {
		t.Fatal(err)
	}
	if err := s.Retire(t.Context()); err != nil {
		t.Fatal(err)
	}
	if s.Advance(a, next) != ErrRetired {
		t.Fatal("advanced retired boot")
	}
}

func TestOpenRelay(t *testing.T) {
	var h Host
	for _, routes := range [][]relay.Route{{a, b}, {a}} {
		wire, peer := net.Pipe()
		defer peer.Close()
		boot := begin(t, &h, wire, routes...)
		open := func(route relay.Route, want error) {
			t.Helper()
			err := boot.Run(t.Context(), a, func(context.Context) error {
				link, err := boot.OpenRelay(route, relay.NewKey(), false)
				if link != nil {
					defer link.Close()
				}
				if (link == nil) != (want != nil) {
					t.Fatal("unexpected link", err)
				}
				return err
			})
			if err != want {
				t.Fatal("relay admission", err, want)
			}
		}
		if len(routes) == 2 {
			open(a, relay.ErrProtocol)
		} else {
			open(b, ErrRetired)
			open(a, nil)
			open(a, relay.ErrProtocol)
		}
		if err := boot.Retire(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := boot.OpenRelay(a, relay.NewKey(), false); err != ErrRetired {
			t.Fatal("retired relay", err)
		}
	}
}

type countedWire struct {
	net.Conn
	calls   atomic.Int32
	failure error
}

func (w *countedWire) Close() error {
	if w.calls.Add(1) != 1 {
		return net.ErrClosed
	}
	w.Conn.Close()
	return w.failure
}

func TestOpenRelayClose(t *testing.T) {
	for _, mode := range []string{"link first", "boot first", "close failure"} {
		t.Run(mode, func(t *testing.T) {
			var h Host
			wire, peer := net.Pipe()
			defer peer.Close()
			w := &countedWire{Conn: wire}
			if mode == "close failure" {
				w.failure = io.ErrUnexpectedEOF
			}
			boot := begin(t, &h, w, a)
			var link *relay.Link
			err := boot.Run(t.Context(), a, func(context.Context) error {
				var err error
				link, err = boot.OpenRelay(a, relay.NewKey(), true)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if mode != "boot first" {
				link.Close()
			}
			if err := boot.Retire(t.Context()); err != w.failure {
				t.Fatal("wrong close result", err)
			}
			link.Close()
			if got := w.calls.Load(); got != 1 {
				t.Fatal("wire closes", got)
			}
			next, err := h.Begin(nop, a)
			if w.failure != nil {
				if err != ErrBusy {
					t.Fatal("reused after failed close", err)
				}
			} else if err != nil || next.Retire(t.Context()) != nil {
				t.Fatal("failed to reuse host", err)
			}
		})
	}
}
