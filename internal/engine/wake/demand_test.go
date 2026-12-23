//go:build darwin || linux

package wake

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

func demandPort(t *testing.T, sleep recovery.Record) (*forward.Port, forward.Route) {
	t.Helper()
	route := forward.Route{Service: forward.Service{Project: sleep.Project, Slot: 1}, Generation: sleep.Generation + 1}
	p, err := forward.Reserve(route.Service, 0)
	check(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		check(t, p.Close(ctx))
	})
	return p, route
}

func TestArmIdentity(t *testing.T) {
	s := journal(t, t.TempDir())
	g, sleep := project(t, s, 1)
	p, route := demandPort(t, sleep)
	serve := func(context.Context, forward.Route, net.Conn) {}
	for _, which := range []string{"owner", "volume", "generation", "exhausted", "phase", "service", "project", "route"} {
		r, target := sleep, route
		want := recovery.ErrStale
		switch which {
		case "owner":
			r.Project[0]++
		case "volume":
			r.Volume++
		case "generation":
			r.Generation++
			target.Generation++
		case "exhausted":
			want = recovery.ErrInvalid
			r.Generation = ^uint64(0)
			target.Generation = 0
		case "phase":
			want = recovery.ErrInvalid
			r.Phase = recovery.Stopped
		case "service":
			want = forward.ErrRoute
			target.Slot++
		case "project":
			target.Project[0]++
		case "route":
			target.Generation++
		}
		if err := g.Arm(r, p, target, serve); err != want {
			t.Fatal(which, err, "want", want)
		}
	}
	if _, err := g.Claim(t.Context()); err != recovery.ErrInvalid {
		t.Fatal("unarmed claim", err)
	}
	if _, err := s.Update(sleep, recovery.Stopped); err != nil {
		t.Fatal(err)
	}
	if err := g.Arm(sleep, p, route, serve); err != recovery.ErrStale {
		t.Fatal("armed after stop", err)
	}
	// No rejected arm may have activated even the correct generation.
	check(t, p.Activate(route, serve))
}

func TestClaimCurrent(t *testing.T) {
	for _, change := range []string{"stop", "interrupt", "supersede", "closed"} {
		t.Run(change, func(t *testing.T) {
			dir := t.TempDir()
			s := journal(t, dir)
			g, sleep := project(t, s, 1)
			p, route := demandPort(t, sleep)
			check(t, g.Arm(sleep, p, route, func(context.Context, forward.Route, net.Conn) {}))
			starting := start(t, g)
			want := context.Canceled
			switch change {
			case "stop":
				check(t, g.Stop())
			case "interrupt":
				g.Interrupt()
			case "supersede":
				_, err := s.Recover(sleep.Key)
				check(t, err)
				want = recovery.ErrStale
			case "closed":
				check(t, s.Close())
				want = os.ErrClosed
			}
			if r, err := g.Claim(t.Context()); err != want || r != (recovery.Record{}) {
				t.Fatal(r, err)
			}
			if err := g.Ready(starting); err != want {
				t.Fatal("late ready", err)
			}
			check(t, g.Drain(t.Context()))
			if change == "closed" {
				if err := g.Stop(); err != os.ErrClosed {
					t.Fatal("lost read failure", err)
				}
				reopened := journal(t, dir)
				if got, err := reopened.Load(sleep.Key); err != nil || got != starting {
					t.Fatal("changed pending intent", got, err)
				}
				recovered, err := reopened.Recover(sleep.Key)
				check(t, err)
				starting.Generation++
				if recovered != starting {
					t.Fatal("expected a new reservation", recovered)
				}
			}
		})
	}
}

func TestClaimWait(t *testing.T) {
	for _, stop := range []bool{false, true} {
		s := journal(t, t.TempDir())
		g, sleep := project(t, s, 1)
		p, route := demandPort(t, sleep)
		check(t, g.Arm(sleep, p, route, func(context.Context, forward.Route, net.Conn) {}))
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		type result struct {
			record recovery.Record
			err    error
		}
		out := make(chan result, 2)
		for range 2 {
			go func() {
				r, err := g.Claim(ctx)
				out <- result{r, err}
			}()
		}
		var want recovery.Record
		if stop {
			check(t, g.Stop())
		} else {
			want = start(t, g)
		}
		a, b := <-out, <-out
		cancel()
		if stop {
			if a != (result{err: context.Canceled}) || b != a {
				t.Fatal("claim without traffic", a, b)
			}
		} else {
			if a.err != nil {
				a, b = b, a
			}
			if a != (result{record: want}) || b != (result{err: recovery.ErrStale}) {
				t.Fatal("expected a single claim", a, b)
			}
			check(t, g.Stop())
		}
		check(t, g.Drain(t.Context()))
	}
}

func connectDemand(t *testing.T, p *forward.Port) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("tcp4", p.Address(), time.Second)
	check(t, err)
	t.Cleanup(func() { c.Close() })
	check(t, c.SetDeadline(time.Now().Add(5*time.Second)))
	return c
}

func TestDemandCycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := journal(t, t.TempDir())
	g, sleep := project(t, s, 1)
	p, route := demandPort(t, sleep)
	type joined struct {
		first bool
		r     recovery.Record
	}
	joins := make(chan joined, 2)
	completed := make(chan error, 2)
	held, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	firstCtx, drop := context.WithCancel(ctx)
	defer drop()
	// Each connection represents one already validated request.
	serve := func(req context.Context, actual forward.Route, c net.Conn) {
		if route != actual {
			t.Error("wrong route", actual)
			return
		}
		r, first, err := g.Join(req)
		if err != nil {
			t.Error(err)
			return
		}
		if first {
			req = firstCtx
		}
		joins <- joined{first, r}
		completed <- g.Dispatch(req, func(run context.Context, saved recovery.Record) error {
			if first || saved.Generation != actual.Generation || saved.Phase != recovery.Ready {
				return recovery.ErrStale
			}
			if _, err := c.Write([]byte("ok")); err != nil {
				return err
			}
			close(held)
			<-run.Done()
			select {
			case <-release:
			case <-ctx.Done():
			}
			return run.Err()
		})
	}
	check(t, g.Arm(sleep, p, route, serve))
	if err := g.Arm(sleep, p, route, serve); err != recovery.ErrInvalid {
		t.Fatal("armed twice", err)
	}
	if err := g.Drain(ctx); err != recovery.ErrInvalid {
		t.Fatal("drained live gate", err)
	}
	if err := g.Observe(ctx, func(context.Context, recovery.Record) error { return nil }); err != recovery.ErrInvalid {
		t.Fatal("observation started launch", err)
	}
	if got, err := s.Load(sleep.Key); err != nil || got != sleep {
		t.Fatal("armed route woke without traffic", got, err)
	}
	waitJoin := func(first bool) recovery.Record {
		t.Helper()
		select {
		case j := <-joins:
			if j.first != first || j.r.Phase != recovery.Starting {
				t.Fatal(j)
			}
			return j.r
		case <-ctx.Done():
			t.Fatal(ctx.Err())
			return recovery.Record{}
		}
	}
	first := connectDemand(t, p)
	starting := waitJoin(true)
	second := connectDemand(t, p)
	if other := waitJoin(false); other != starting {
		t.Fatal("second launch", other)
	}
	if err := g.Ready(starting); err != recovery.ErrInvalid {
		t.Fatal("published before supervisor claim", err)
	}
	first.Close()
	drop()
	waitCancelled := func() {
		t.Helper()
		select {
		case err := <-completed:
			if err != context.Canceled {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	waitCancelled()
	if _, err := g.Claim(firstCtx); err != context.Canceled {
		t.Fatal("cancelled claim", err)
	}
	if r, err := g.Claim(ctx); err != nil || r != starting {
		t.Fatal("lost launch", r, err)
	}
	if _, err := g.Claim(ctx); err != recovery.ErrStale {
		t.Fatal("claimed twice", err)
	}
	check(t, g.Ready(starting))
	var b [2]byte
	_, err := io.ReadFull(second, b[:])
	check(t, err)
	if string(b[:]) != "ok" {
		t.Fatal("missing response")
	}
	select {
	case <-held:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if slept, err := g.SleepIfIdle(time.Nanosecond); err != nil || slept {
		t.Fatal("lost active request", err)
	}
	check(t, g.Sleep())
	if err := g.Drain(firstCtx); !errors.Is(err, context.Canceled) {
		t.Fatal("drained held request", err)
	}
	saved, err := s.Load(sleep.Key)
	check(t, err)
	next, err := Open(s, sleep.Key, time.Second)
	check(t, err)
	later := route
	later.Generation++
	resume := func(req context.Context, actual forward.Route, c net.Conn) {
		r, first, err := next.Join(req)
		if err != nil || !first || actual != later {
			t.Error("new request", r, first, actual, err)
			return
		}
		completed <- next.Dispatch(req, func(context.Context, recovery.Record) error {
			return errors.New("served stopped launch")
		})
	}
	if err := next.Arm(saved, p, later, resume); err != forward.ErrBusy {
		t.Fatal("replaced draining handler", err)
	}
	unblock()
	waitCancelled()
	check(t, g.Drain(ctx))
	check(t, next.Arm(saved, p, later, resume))
	if err := g.Drain(ctx); err != forward.ErrRoute {
		t.Fatal("old route drained new service", err)
	}
	connectDemand(t, p)
	r, err := next.Claim(ctx)
	check(t, err)
	if r.Generation != later.Generation || r.Key != sleep.Key || r.Phase != recovery.Starting {
		t.Fatal(r)
	}
	check(t, next.Stop())
	waitCancelled()
	if err := next.Ready(r); err != context.Canceled {
		t.Fatal("revived stopped service", err)
	}
	check(t, next.Drain(ctx))
	r.Phase = recovery.Stopped
	if got, err := s.Load(sleep.Key); err != nil || got != r {
		t.Fatal("lost stop", got, err)
	}
}
