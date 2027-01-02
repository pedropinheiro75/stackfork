//go:build linux || darwin

package visithttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// Read through EOF. The client can see the entire body before the
// handler has released its visit slot.
func completedVisit(t *testing.T, port *forward.Port, expected int64) {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", port.Address(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintf(conn, "POST / HTTP/1.1\r\nHost: %s\r\nX-Stackfork-Visit: 1\r\n\r\n", port.Address()); err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(conn)
	headers, body, ok := strings.Cut(string(reply), "\r\n\r\n")
	if err != nil || !ok || !strings.HasPrefix(headers, "HTTP/1.1 200 ") || body != fmt.Sprintf(`{"visits":%d}`, expected) {
		t.Fatal(string(reply), err)
	}
}

func TestVisitHTTPCycleStop(t *testing.T) {
	for _, scenario := range []string{"deadline awake", "deadline reaping", "cancel awake", "cancel reaping", "full"} {
		t.Run(scenario, func(t *testing.T) {
			store, sleep, port := sleepingCounter(t)
			limit, cancelLimit := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancelLimit()
			expired := strings.HasPrefix(scenario, "deadline")
			timeout := 5 * time.Second
			if expired {
				timeout = 2 * time.Second
			}
			ctx, cancel := context.WithTimeout(limit, timeout)
			defer cancel()
			prior := int64(4)
			if scenario == "full" {
				prior = math.MaxInt64 - 1
			}
			quiet := time.Hour
			reaping := strings.HasSuffix(scenario, "reaping")
			if reaping {
				quiet = 10 * time.Millisecond
			}
			guest := &cycleGuest{total: prior}
			guest.onReap = func() {
				if !guest.stopped {
					t.Error("reap preceded stop")
				}
				saved, err := store.Load(sleep.Key)
				phase := recovery.Stopped
				if reaping {
					phase = recovery.Sleeping
				}
				if err != nil || saved.Phase != phase {
					t.Error("wrong intent before reap", saved, err)
				}
				if reaping {
					if !expired {
						cancel()
					}
					<-ctx.Done()
				}
			}
			calls := 0
			launch := func(context.Context, recovery.Record, int64) (Guest, error) { calls++; return guest, nil }
			done := make(chan struct{})
			var total int64
			var err error
			go func() {
				defer close(done)
				total, err = ServeSleeping(ctx, store, port, sleep, prior, quiet, launch)
			}()
			waitArmed(t, limit, port)
			completedVisit(t, port, prior+1)
			if scenario == "cancel awake" {
				cancel()
			}
			select {
			case <-done:
			case <-limit.Done():
				t.Fatal("supervisor did not stop")
			}
			saved, loadErr := store.Load(sleep.Key)
			if loadErr != nil || saved.Phase != recovery.Stopped || saved.Generation != sleep.Generation+1 || calls != 1 || !guest.stopped || !guest.reaped {
				t.Fatal("unexpected teardown", saved, loadErr, calls, guest)
			}
			if expired {
				if total != 0 || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal("deadline reported as success", total, err)
				}
			} else if total != prior+1 || err != nil {
				t.Fatal(total, err)
			}
		})
	}
}

type interruptedGuest struct {
	cycleGuest
	exit      chan struct{}
	interrupt context.CancelFunc
}

func (g *interruptedGuest) Done() <-chan struct{} { return g.exit }

func (g *interruptedGuest) VisitJSON(ctx context.Context) ([]byte, error) {
	if g.interrupt == nil {
		return g.cycleGuest.VisitJSON(ctx)
	}
	g.interrupt()
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestVisitHTTPCycleInterrupted(t *testing.T) {
	for _, phase := range []string{"launch", "visit", "exit"} {
		t.Run(phase, func(t *testing.T) {
			store, sleep, port := sleepingCounter(t)
			limit, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			ctx, cancel := context.WithCancel(limit)
			defer cancel()
			guest := &interruptedGuest{exit: make(chan struct{})}
			launch := func(boot context.Context, _ recovery.Record, _ int64) (Guest, error) {
				if phase == "launch" {
					cancel()
					<-boot.Done()
				}
				if phase == "visit" {
					guest.interrupt = cancel
				}
				return guest, nil
			}
			done := make(chan bool, 1)
			go func() {
				total, err := ServeSleeping(ctx, store, port, sleep, 0, time.Hour, launch)
				done <- total == 0 && err != nil
			}()
			waitArmed(t, limit, port)
			if phase == "exit" {
				completedVisit(t, port, 1)
				close(guest.exit)
			} else if code, _ := cycleRequest(limit, port, "POST"); code == 200 {
				t.Fatal("interrupted visit succeeded")
			}
			select {
			case failed := <-done:
				if !failed || !guest.reaped || guest.stopped || limit.Err() != nil {
					t.Fatal("unsafe interruption", failed, guest)
				}
			case <-limit.Done():
				t.Fatal("interruption stranded supervisor")
			}
			saved, err := store.Load(sleep.Key)
			if err != nil || saved.Phase != recovery.Stopped || saved.Generation != sleep.Generation+1 {
				t.Fatal(saved, err)
			}
		})
	}
}

func TestVisitHTTPCycleExhausted(t *testing.T) {
	store, sleep, port := sleepingCounter(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	launch := func(context.Context, recovery.Record, int64) (Guest, error) {
		t.Fatal("unexpected launch")
		return nil, nil
	}
	total, err := ServeSleeping(ctx, store, port, sleep, math.MaxInt64, time.Second, launch)
	if err == nil || total != 0 || ctx.Err() != nil {
		t.Fatal(total, err)
	}
	if saved, err := store.Load(sleep.Key); err != nil || saved != sleep {
		t.Fatal(saved, err)
	}
}
