package relay

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestProjectCycle(t *testing.T) {
	a, b := net.Pipe()
	k := NewKey()
	old := Route{Project: [32]byte{2}, Generation: 4, Service: 1}
	next := old
	next.Generation++
	bad := old
	bad.Generation = ^uint64(0)
	if _, err := OpenProjectCycle(a, Host, route, bad, k); err != ErrProtocol {
		t.Fatal("generation overflow")
	}
	h, err := OpenProjectCycle(a, Host, route, old, k)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	g, err := OpenProjectCycle(b, Guest, route, old, k)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	echo := func(_ context.Context, p []byte) ([]byte, error) { return p, nil }
	reject := func(r Route) {
		if _, err := h.Call(ctx, r, []byte("bad")); err != ErrProtocol {
			t.Fatal("unexpected call", r, err)
		}
		if g.Respond(ctx, r, echo) != ErrProtocol {
			t.Fatal("unexpected response", r)
		}
	}
	turn := func(r Route) {
		done := make(chan error, 1)
		go func() { done <- g.Respond(ctx, r, echo) }()
		if p, err := h.Call(ctx, r, r.Project[:]); err != nil || string(p) != string(r.Project[:]) {
			t.Fatal("wrong reply", r, err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 2)
	go func() {
		done <- g.Respond(ctx, old, func(context.Context, []byte) ([]byte, error) {
			close(entered)
			select {
			case <-release:
				return []byte("ok"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
	}()
	go func() { _, err := h.Call(ctx, old, []byte("one")); done <- err }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	turn(route)
	close(release)
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	reject(next)
	turn(old)
	reject(old)
	for range 3 {
		turn(next)
		turn(route)
	}
	reject(next)
	turn(route)
}

func TestProjectCycleProfile(t *testing.T) {
	a, b := net.Pipe()
	k := NewKey()
	old := Route{Project: [32]byte{2}, Generation: 4, Service: 1}
	h, err := OpenProjectCycle(a, Host, route, old, k)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	g, err := OpenProjectSeries(b, Guest, route, old, k)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if _, err := h.Write([]byte("control")); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Read(make([]byte, 1)); err != ErrProtocol {
		t.Fatal("accepted another profile", err)
	}
}

func TestProjectCycleCancellation(t *testing.T) {
	t.Run("cycle", func(t *testing.T) { checkCycleCancellation(t, OpenProjectCycle, false) })
	t.Run("retry", func(t *testing.T) { checkCycleCancellation(t, OpenProjectRetry, true) })
}

func checkCycleCancellation(t *testing.T, open func(Wire, Role, Route, Route, Key) (*Projects, error), retry bool) {
	for _, id := range []byte{1, 2} {
		a, b := net.Pipe()
		k := NewKey()
		primary := Route{Project: [32]byte{2}, Generation: 4, Service: 1}
		h, err := open(a, Host, route, primary, k)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		g, err := open(b, Guest, route, primary, k)
		if err != nil {
			t.Fatal(err)
		}
		defer g.Close()
		dropped, live := route, primary
		if id == 2 {
			dropped, live = live, dropped
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		call, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		if retry && id == 2 {
			// A cancelled third turn is not an interruption acknowledgement.
			for range 2 {
				go func() {
					done <- g.Respond(ctx, primary, func(_ context.Context, p []byte) ([]byte, error) { return p, nil })
				}()
				if _, err := h.Call(ctx, primary, []byte("ok")); err != nil || <-done != nil {
					t.Fatal("first generation failed", err)
				}
			}
			dropped.Generation++
		}
		go func() {
			done <- g.Respond(ctx, dropped, func(ctx context.Context, _ []byte) ([]byte, error) {
				stop()
				<-ctx.Done()
				return nil, ctx.Err()
			})
		}()
		if _, err := h.Call(call, dropped, []byte("cancel")); err != context.Canceled || <-done != context.Canceled {
			t.Fatal("cancel failed", err)
		}
		if _, err := h.Call(ctx, dropped, []byte("retry")); err != ErrProtocol {
			t.Fatal("retry", err)
		}
		if retry && id == 2 {
			next := dropped
			next.Generation++
			if _, err := h.Call(ctx, next, []byte("new")); err != ErrProtocol || g.Respond(ctx, next, func(context.Context, []byte) ([]byte, error) { return nil, nil }) != ErrProtocol {
				t.Fatal("retried an uncertain turn", err)
			}
		}
		go func() {
			done <- g.Respond(ctx, live, func(_ context.Context, p []byte) ([]byte, error) { return p, nil })
		}()
		if reply, err := h.Call(ctx, live, []byte("live")); err != nil || string(reply) != "live" || <-done != nil {
			t.Fatal("lost other route", err)
		}
	}
}

func TestProjectRetry(t *testing.T) {
	a, b := net.Pipe()
	k := NewKey()
	old := Route{Project: [32]byte{2}, Generation: ^uint64(0) - 2, Service: 1}
	failed, retry := old, old
	failed.Generation++
	retry.Generation += 2
	for _, bad := range []Route{failed, retry} {
		if _, err := OpenProjectRetry(a, Host, route, bad, k); err != ErrProtocol {
			t.Fatal("accepted overflowing retry")
		}
	}
	h, err := OpenProjectRetry(a, Host, route, old, k)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	g, err := OpenProjectRetry(b, Guest, route, old, k)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	echo := func(_ context.Context, p []byte) ([]byte, error) { return p, nil }
	turn := func(r Route) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- g.Respond(ctx, r, echo) }()
		p, err := h.Call(ctx, r, []byte("ok"))
		if err != nil || string(p) != "ok" || <-done != nil {
			t.Fatal("failed turn", r.Generation, err)
		}
	}
	for i, want := range []Route{old, old, failed, retry, retry, retry, {}} {
		for _, r := range []Route{old, failed, retry} {
			if r == want {
				continue
			}
			if _, err := h.Call(ctx, r, []byte("bad")); err != ErrProtocol || g.Respond(ctx, r, echo) != ErrProtocol {
				t.Fatal("wrong generation accepted", i, r.Generation)
			}
		}
		if want != (Route{}) {
			turn(want)
		}
		turn(route)
	}
}

func TestRetryProfileMismatch(t *testing.T) {
	a, b := net.Pipe()
	k := NewKey()
	old := Route{Project: [32]byte{2}, Generation: 3, Service: 1}
	h, err := OpenProjectRetry(a, Host, route, old, k)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	g, err := OpenProjectCycle(b, Guest, route, old, k)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if _, err := h.Write([]byte("control")); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Read(make([]byte, 1)); err != ErrProtocol {
		t.Fatal("accepted retry on ordinary cycle", err)
	}
}
