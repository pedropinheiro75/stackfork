package forward

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestReclaimInputs(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	valid := func() error { t.Fatal("checked invalid reservation"); return nil }
	for _, tc := range []struct {
		ctx   context.Context
		s     Service
		n     int
		check func() error
	}{
		{context.Background(), first.Service, 1, valid},
		{ctx, first.Service, 0, valid},
		{ctx, first.Service, 65536, valid},
		{ctx, first.Service, 1, nil},
		{ctx, Service{Project: first.Project}, 1, valid},
		{ctx, Service{Slot: 1}, 1, valid},
	} {
		if _, err := Reclaim(tc.ctx, tc.s, tc.n, tc.check); err != ErrRoute {
			t.Fatal(err)
		}
	}
	cancel()
	if _, err := Reclaim(ctx, first.Service, 1, valid); err != context.Canceled {
		t.Fatal(err)
	}
}

func TestReclaimWait(t *testing.T) {
	for _, mode := range []string{"deadline", "cancel", "stale", "conflict", "success"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 1200*time.Millisecond)
				defer cancel()
				checks, attempts := 0, 0
				reserved := new(Port)
				stale := errors.New("allocation changed")
				check := func() error {
					checks++
					if mode == "stale" && checks == 2 {
						return stale
					}
					return nil
				}
				bind := func(s Service, port int) (*Port, error) {
					attempts++
					if s != first.Service || port != 21453 || checks != attempts || attempts > 3 {
						t.Fatal(s, port, checks, attempts)
					}
					if mode == "success" && attempts == 3 {
						return reserved, nil
					}
					if mode == "conflict" {
						return nil, ErrBusy
					}
					return nil, fmt.Errorf("bind: %w", syscall.EADDRINUSE)
				}
				if mode == "cancel" {
					time.AfterFunc(time.Millisecond, cancel)
				}
				start := time.Now()
				p, err := reclaim(ctx, first.Service, 21453, check, bind)
				if mode == "success" {
					if err != nil || p != reserved || attempts != 3 || checks != 4 || time.Since(start) != time.Second {
						t.Fatal("expected the bound port after two retries and a final check", err, attempts, checks, time.Since(start))
					}
					return
				}
				want, tries, elapsed := error(context.DeadlineExceeded), 3, 1200*time.Millisecond
				switch mode {
				case "cancel":
					want, tries, elapsed = context.Canceled, 1, time.Millisecond
				case "conflict":
					want, tries, elapsed = ErrBusy, 1, 0
				case "stale":
					want, tries, elapsed = stale, 1, 500*time.Millisecond
				}
				if p != nil || !errors.Is(err, want) || attempts != tries || time.Since(start) != elapsed {
					t.Fatal(err, attempts, time.Since(start))
				}
			})
		})
	}
}

func TestReclaimLiveConflict(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	p := reserve(t, first.Service)
	n := p.listener.Addr().(*net.TCPAddr).Port
	checks := 0
	valid := func() error { checks++; return nil }
	if other, err := Reclaim(ctx, first.Service, n, valid); err == nil || other != nil || checks != 1 || ctx.Err() != nil {
		t.Fatal("did not refuse live listener immediately", err, checks)
	}
}

func TestReclaimExactPort(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	// Use a fresh port with no earlier traffic or TIME_WAIT sockets.
	p := reserve(t, first.Service)
	addr := p.Address()
	n := p.listener.Addr().(*net.TCPAddr).Port
	if err := p.Close(ctx); err != nil {
		t.Fatal(err)
	}
	// Reject a superseded reservation after bind. The next call must
	// be able to take the exact same port.
	checks := 0
	if other, err := Reclaim(ctx, first.Service, n, func() error {
		checks++
		if checks == 2 {
			return ErrRoute
		}
		return nil
	}); other != nil || !errors.Is(err, ErrRoute) {
		t.Fatal("stale registration", err)
	}
	expiring, stop := context.WithCancel(ctx)
	defer stop()
	if other, err := reclaim(expiring, first.Service, n, func() error { return nil }, func(s Service, port int) (*Port, error) {
		bound, err := Reserve(s, port)
		stop()
		return bound, err
	}); other != nil || !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled bind", err)
	}
	checks = 0
	owned, err := Reclaim(ctx, first.Service, n, func() error { checks++; return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer owned.Close(context.Background())
	if owned.Address() != addr || checks < 2 {
		t.Fatal("wrong port or missing recheck", owned.Address(), checks)
	}
	if err := owned.Activate(first, func(_ context.Context, _ Route, c net.Conn) { io.WriteString(c, "ok") }); err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(connect(t, owned))
	if err != nil || string(reply) != "ok" {
		t.Fatal(string(reply), err)
	}
}
