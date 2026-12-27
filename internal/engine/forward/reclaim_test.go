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
		if _, err := ReclaimConflict(tc.ctx, tc.s, tc.n, tc.check); err != ErrRoute {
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

// stuckListener stands in for a bound port that fails to close.
type stuckListener struct {
	net.Listener
	err    error
	closes int
}

func (l *stuckListener) Close() error {
	l.closes++
	return l.err
}

// Only ReclaimConflict reports a port in use at the deadline, and only if the
// last bind found it so. Everything else is the same for both functions.
func TestReclaimConflict(t *testing.T) {
	type bindFunc = func(Service, int) (*Port, error)
	taken := fmt.Errorf("bind: %w", syscall.EADDRINUSE)
	stale, stuck := errors.New("allocation changed"), errors.New("listener not closed")
	const limit = 1200 * time.Millisecond
	for _, tc := range []struct {
		name    string
		binds   []error // a nil error binds the port
		check   int     // the check that does the following, or zero
		do      string
		want    error
		busy    bool
		elapsed time.Duration
	}{
		{"expired before a bind", nil, 1, "expire", context.DeadlineExceeded, false, limit},
		{"expired between binds", []error{taken, taken, taken}, 0, "", context.DeadlineExceeded, true, limit},
		{"expired before the next bind", []error{taken}, 2, "expire", context.DeadlineExceeded, true, limit},
		{"expired after a bind", []error{taken, nil}, 3, "expire", context.DeadlineExceeded, false, limit},
		{"canceled before a bind", nil, 1, "cancel", context.Canceled, false, 0},
		{"canceled before the next bind", []error{taken}, 2, "cancel", context.Canceled, false, 500 * time.Millisecond},
		{"changed", []error{taken}, 2, "change", stale, false, 500 * time.Millisecond},
		{"validator deadline", []error{taken}, 2, "deadline", context.DeadlineExceeded, false, 500 * time.Millisecond},
		{"both deadlines", []error{taken}, 2, "both", context.DeadlineExceeded, false, limit},
		{"listener", []error{taken, ErrBusy}, 0, "", ErrBusy, false, 500 * time.Millisecond},
		{"bound", []error{taken, nil}, 0, "", nil, false, 500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, f := range []struct {
				name    string
				reports bool
				reclaim func(context.Context, Service, int, func() error, bindFunc) (*Port, error)
			}{
				{"plain", false, reclaim},
				{"conflict", true, reclaimConflict},
			} {
				t.Run(f.name, func(t *testing.T) {
					synctest.Test(t, func(t *testing.T) {
						ctx, cancel := context.WithTimeout(t.Context(), limit)
						defer cancel()
						ln := &stuckListener{err: stuck}
						reserved := &Port{service: first.Service, listener: ln, stopped: make(chan struct{})}
						checks, attempts := 0, 0
						check := func() error {
							checks++
							if checks != tc.check {
								return nil
							}
							switch tc.do {
							case "expire":
								<-ctx.Done()
							case "cancel":
								cancel()
							case "change":
								return stale
							case "deadline":
								if ctx.Err() != nil {
									t.Fatal("the wait expired before validation")
								}
								return context.DeadlineExceeded
							case "both":
								<-ctx.Done()
								return context.DeadlineExceeded
							}
							return nil
						}
						bind := func(s Service, port int) (*Port, error) {
							attempts++
							if s != first.Service || port != 21453 || attempts > len(tc.binds) {
								t.Fatal("unexpected bind", s, port, attempts)
							}
							if err := tc.binds[attempts-1]; err != nil {
								return nil, err
							}
							return reserved, nil
						}
						start := time.Now()
						p, err := f.reclaim(ctx, first.Service, 21453, check, bind)
						if attempts != len(tc.binds) || time.Since(start) != tc.elapsed {
							t.Fatal("wrong attempts or time", attempts, time.Since(start), err)
						}
						if tc.want == nil {
							if err != nil || p != reserved || ln.closes != 0 {
								t.Fatal("expected the bound port", err, ln.closes)
							}
							return
						}
						busy := tc.busy && f.reports
						if p != nil || !errors.Is(err, tc.want) || errors.Is(err, syscall.EADDRINUSE) != busy {
							t.Fatal("wrong reason for a failed wait", err)
						}
						// A port that was bound is closed once, and the
						// failure to close it is reported too.
						bound := tc.binds != nil && tc.binds[len(tc.binds)-1] == nil
						if errors.Is(err, stuck) != bound || bound != (ln.closes == 1) {
							t.Fatal("wrong result of the close", err, ln.closes)
						}
						if !busy && !bound && err != tc.want {
							t.Fatal("changed a plain error", err)
						}
					})
				})
			}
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
