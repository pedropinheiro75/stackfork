//go:build darwin || linux

package wake

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func TestPrepareStart(t *testing.T) {
	s := journal(t, t.TempDir())
	stopped, err := s.Create(recovery.Key{Project: [32]byte{1}, Volume: 1})
	check(t, err)
	port, route := demandPort(t, stopped)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := Open(s, stopped.Key, time.Second); err != recovery.ErrNotSleeping {
		t.Fatal("demand started a stopped project", err)
	}
	entered := make(chan *Gate, 1)
	result := make(chan error, 1)
	serve := func(call context.Context, g *Gate, got forward.Route, c net.Conn) {
		if got != route {
			result <- forward.ErrRoute
			return
		}
		entered <- g
		result <- g.DispatchService(call, func(_ context.Context, ready recovery.Record, link *relay.Link) error {
			if ready.Key != stopped.Key || ready.Generation != route.Generation || ready.Phase != recovery.Ready || link == nil {
				return recovery.ErrStale
			}
			_, err := c.Write([]byte("ready"))
			return err
		})
	}
	type attempt struct {
		g   *Gate
		r   recovery.Record
		err error
	}
	attempts := make(chan attempt, 2)
	for range 2 {
		go func() {
			g, r, err := PrepareStart(s, stopped, port, 4*time.Second, serve)
			attempts <- attempt{g, r, err}
		}()
	}
	win, lose := <-attempts, <-attempts
	if win.err == recovery.ErrStale {
		win, lose = lose, win
	}
	check(t, win.err)
	g, r := win.g, win.r
	if lose.err != recovery.ErrStale || lose.g != nil || lose.r != (recovery.Record{}) || r.Key != stopped.Key || r.Phase != recovery.Starting || r.Generation != stopped.Generation+1 {
		t.Fatal("expected one exact reservation", win, lose)
	}
	if _, err := g.Claim(ctx); err != recovery.ErrInvalid || g.Ready(r) != recovery.ErrInvalid {
		t.Fatal("bypassed launch", err)
	}
	b := newTestBoot(t, r)
	// No incoming request is needed for this launch.
	p, quit := startChild(t, g, r, b.boot)
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", port.Address())
	check(t, err)
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	check(t, conn.SetDeadline(deadline))
	select {
	case owner := <-entered:
		if owner != g {
			t.Fatal("wrong gate")
		}
	case err := <-result:
		t.Fatal("early reply", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if got, err := s.Load(r.Key); err != nil || got != r || g.Ready(r) != recovery.ErrInvalid {
		t.Fatal("premature readiness", got, err)
	}
	server := b.serve(t, healthy)
	_, err = p.Connect(b.key, b.service, false)
	check(t, err)
	data, err := io.ReadAll(conn)
	check(t, err)
	check(t, <-result)
	if string(data) != "ready" {
		t.Fatal("request did not reach ready gate")
	}
	check(t, g.Sleep())
	done := make(chan error, 1)
	go func() { done <- p.Finish(ctx, Graceful) }()
	select {
	case err := <-server:
		check(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	quit()
	check(t, <-done)
	r.Phase = recovery.Sleeping
	if _, _, err := PrepareStart(s, r, port, time.Second, serve); err != recovery.ErrInvalid {
		t.Fatal("explicit start consumed sleep", err)
	}
	wake, err := Open(s, r.Key, time.Second)
	check(t, err)
	route.Generation++
	check(t, wake.Arm(r, port, route, func(context.Context, forward.Route, net.Conn) {}))
	next, first, err := wake.Join(ctx)
	if err != nil || !first || next.Generation != route.Generation || next.Phase != recovery.Starting {
		t.Fatal("ordinary wake", next, err)
	}
	check(t, wake.Stop())
	check(t, wake.Drain(ctx))
	if _, err := Open(s, r.Key, time.Second); err != recovery.ErrNotSleeping {
		t.Fatal("lost manual stop", err)
	}
	if _, _, err := PrepareStart(s, stopped, port, time.Second, serve); err != recovery.ErrStale {
		t.Fatal("reused initial stop", err)
	}
}

func TestPrepareStartRefusal(t *testing.T) {
	s := journal(t, t.TempDir())
	r, err := s.Create(recovery.Key{Project: [32]byte{1}, Volume: 1})
	check(t, err)
	port, _ := demandPort(t, r)
	serve := func(context.Context, *Gate, forward.Route, net.Conn) {}
	other := r
	other.Project[0]++
	foreign, _ := demandPort(t, other)
	if _, _, err := PrepareStart(s, r, foreign, time.Second, serve); err != forward.ErrRoute {
		t.Fatal("wrong project", err)
	}
	if _, _, err := PrepareStart(s, r, port, 0, serve); err != recovery.ErrInvalid {
		t.Fatal("no deadline", err)
	}
	if _, _, err := PrepareStart(s, r, port, time.Second, nil); err != recovery.ErrInvalid {
		t.Fatal("no handler", err)
	}
	if got, err := s.Load(r.Key); err != nil || got != r {
		t.Fatal("invalid input consumed generation", got, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	g, start, err := PrepareStart(s, r, port, time.Millisecond, serve)
	check(t, err)
	select {
	case <-g.Done():
	case <-ctx.Done():
		t.Fatal("no deadline")
	}
	check(t, g.Drain(ctx))
	start.Phase = recovery.Stopped
	if got, err := s.Load(r.Key); err != nil || got != start {
		t.Fatal("lost timeout stop", got, err)
	}
	check(t, port.Close(ctx))
	if g, got, err := PrepareStart(s, start, port, time.Second, serve); !errors.Is(err, net.ErrClosed) || g != nil || got != (recovery.Record{}) {
		t.Fatal("closed port", got, err)
	}
	start.Generation++
	if got, err := s.Load(r.Key); err != nil || got != start {
		t.Fatal("lost activation rollback", got, err)
	}
}

func TestPrepareStartAfterArmedStop(t *testing.T) {
	s := journal(t, t.TempDir())
	g, sleep := project(t, s, 1)
	p, route := demandPort(t, sleep)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	check(t, g.Arm(sleep, p, route, func(context.Context, forward.Route, net.Conn) {}))
	check(t, g.Stop())
	check(t, g.Drain(ctx))
	stopped, err := s.Load(sleep.Key)
	check(t, err)
	if stopped.Phase != recovery.Stopped {
		t.Fatal("lost manual stop", stopped)
	}
	if _, err := s.Wake(sleep); err != recovery.ErrStale {
		t.Fatal("late wake", err)
	}
	start, r, err := PrepareStart(s, stopped, p, time.Second, func(context.Context, *Gate, forward.Route, net.Conn) {})
	if err != nil {
		t.Fatal("first explicit start after stop", err)
	}
	if stopped.Generation != route.Generation || r.Generation != route.Generation+1 || r.Phase != recovery.Starting {
		t.Fatal("reused an armed generation", stopped, r)
	}
	if err := g.Drain(ctx); err != forward.ErrRoute {
		t.Fatal("old drain retired new generation", err)
	}
	check(t, start.Stop())
	check(t, start.Drain(ctx))
	r.Phase = recovery.Stopped
	if got, err := s.Load(r.Key); err != nil || got != r {
		t.Fatal("lost explicit stop", got, err)
	}
}
