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

func lostLauncher(t *testing.T) (*Process, *recovery.Store, recovery.Record) {
	t.Helper()
	g, s, r := armed(t)
	b := newTestBoot(t, r)
	p, quit := startChild(t, g, r, b.boot)
	quit()
	if err := p.Wait(); !errors.Is(err, ErrStartupLost) {
		t.Fatal("expected startup loss", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := p.Finish(ctx, Disconnect); !errors.Is(err, ErrUnexpectedExit) {
		t.Fatal("missing exit", err)
	}
	return p, s, r
}

func TestReplacement(t *testing.T) {
	old, s, r := lostLauncher(t)
	port := old.gate.demand.port
	address := port.Address()
	r.Generation++
	ready := r
	ready.Phase = recovery.Ready
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan *Gate, 1)
	response := make(chan error, 1)
	serve := func(call context.Context, g *Gate, route forward.Route, c net.Conn) {
		if route.Project != r.Project || route.Generation != r.Generation || route.Slot != 1 {
			response <- errors.New("wrong route")
			return
		}
		entered <- g
		response <- g.DispatchService(call, func(exchange context.Context, current recovery.Record, link *relay.Link) error {
			if current != ready {
				return errors.New("wrong launch")
			}
			reply, err := link.Call(exchange, 1, []byte("read"))
			if err != nil {
				return err
			}
			_, err = c.Write(reply)
			return err
		})
	}
	type result struct {
		gate  *Gate
		saved recovery.Record
		err   error
	}
	attempts := make(chan result, 2)
	for range 2 {
		go func() {
			g, saved, err := old.PrepareReplacement(4*time.Second, serve)
			attempts <- result{g, saved, err}
		}()
	}
	win, lose := <-attempts, <-attempts
	if win.err == recovery.ErrStale {
		win, lose = lose, win
	}
	check(t, win.err)
	g := win.gate
	if win.saved != r || lose.err != recovery.ErrStale || lose.gate != nil || lose.saved != (recovery.Record{}) {
		t.Fatal("replacement race", win, lose)
	}
	if _, err := g.Claim(ctx); err != recovery.ErrInvalid || g.Ready(r) != recovery.ErrInvalid {
		t.Fatal("plain publisher accepted", err)
	}
	b := newTestBoot(t, r)
	// The launch must not depend on the first connection.
	p, quit := startChild(t, g, r, b.boot)
	if got, first, err := g.Join(ctx); got != r || first || err != nil {
		t.Fatal("second reservation", got, first, err)
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	check(t, err)
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	check(t, conn.SetDeadline(deadline))
	select {
	case owner := <-entered:
		if owner != g {
			t.Fatal("wrong handler owner")
		}
	case err := <-response:
		t.Fatal("early reply", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if saved, err := s.Load(r.Key); saved != r || err != nil {
		t.Fatal("early publication", saved, err)
	}
	server := b.serve(t, healthy)
	_, err = p.Connect(b.key, b.service, false)
	check(t, err)
	check(t, b.guest.Respond(ctx, 1, func(_ context.Context, request []byte) ([]byte, error) {
		if string(request) != "read" {
			return nil, errors.New("unexpected request")
		}
		return []byte("restored"), nil
	}))
	body, err := io.ReadAll(conn)
	check(t, err)
	if string(body) != "restored" {
		t.Fatal("wrong reply", string(body))
	}
	check(t, <-response)
	check(t, g.Stop())
	finished := make(chan error, 1)
	go func() { finished <- p.Finish(ctx, Graceful) }()
	select {
	case err := <-server:
		check(t, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	quit()
	check(t, <-finished)
	r.Phase = recovery.Stopped
	if saved, err := s.Load(r.Key); saved != r || err != nil {
		t.Fatal("lost stop", saved, err)
	}
	if _, _, err := p.PrepareReplacement(time.Second, serve); err != recovery.ErrInvalid {
		t.Fatal("restarted stopped service", err)
	}
}

func TestReplacementRefusal(t *testing.T) {
	for _, mode := range []string{"invalid", "closed port", "timeout", "stop", "superseded"} {
		t.Run(mode, func(t *testing.T) {
			old, s, r := lostLauncher(t)
			serve := func(context.Context, *Gate, forward.Route, net.Conn) {}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			limit := 2 * time.Second
			switch mode {
			case "invalid":
				if _, _, err := old.PrepareReplacement(0, serve); err != recovery.ErrInvalid {
					t.Fatal(err)
				}
				if _, _, err := old.PrepareReplacement(limit, nil); err != recovery.ErrInvalid {
					t.Fatal(err)
				}
				if got, err := s.Load(r.Key); got != r || err != nil {
					t.Fatal("consumed reservation", got, err)
				}
				return
			case "closed port":
				check(t, old.gate.demand.port.Close(ctx))
			case "timeout":
				limit = time.Millisecond
			}
			g, got, err := old.PrepareReplacement(limit, serve)
			r.Generation++
			if mode == "closed port" {
				if !errors.Is(err, net.ErrClosed) || g != nil || got != (recovery.Record{}) {
					t.Fatal("missing bind failure", got, err)
				}
				r.Phase = recovery.Stopped
			} else {
				check(t, err)
				if got != r {
					t.Fatal("wrong replacement", got)
				}
				switch mode {
				case "timeout":
					select {
					case <-g.Done():
					case <-ctx.Done():
						t.Fatal("no startup deadline")
					}
					if g.launchFailure() != context.DeadlineExceeded {
						t.Fatal("wrong expiry", g.launchFailure())
					}
					r.Phase = recovery.Stopped
				case "stop":
					check(t, g.Stop())
					if _, err := g.claim(ctx, new(Process)); err != context.Canceled {
						t.Fatal("claim after stop", err)
					}
					r.Phase = recovery.Stopped
				case "superseded":
					r, err = s.Recover(r.Key)
					check(t, err)
					if _, err := g.claim(ctx, new(Process)); err != recovery.ErrStale {
						t.Fatal("stale claim", err)
					}
				}
				check(t, g.Drain(ctx))
			}
			if saved, err := s.Load(r.Key); saved != r || err != nil {
				t.Fatal("wrong saved intent", saved, err)
			}
		})
	}
}
