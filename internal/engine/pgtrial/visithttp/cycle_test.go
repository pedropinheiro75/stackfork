//go:build linux || darwin

package visithttp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

type cycleGuest struct {
	total           int64
	fault           string
	stopped, reaped bool
	onReap          func()
}

func (g *cycleGuest) Done() <-chan struct{} {
	if g.fault == "exit" {
		done := make(chan struct{})
		close(done)
		return done
	}
	return nil
}

func (g *cycleGuest) VisitJSON(context.Context) ([]byte, error) {
	g.total++
	if g.fault == "visit" {
		return nil, io.ErrUnexpectedEOF
	}
	return fmt.Appendf(nil, `{"visits":%d}`, g.total), nil
}
func (g *cycleGuest) Stop(context.Context) error {
	g.stopped = true
	if g.fault == "stop" {
		return io.ErrUnexpectedEOF
	}
	return nil
}
func (g *cycleGuest) Reap(context.Context) error {
	g.reaped = true
	if g.onReap != nil {
		g.onReap()
	}
	if g.fault == "reap" {
		return io.ErrUnexpectedEOF
	}
	return nil
}

func sleepingCounter(t *testing.T) (*recovery.Store, recovery.Record, *forward.Port) {
	t.Helper()
	port, _ := reserve(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := recovery.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	record, err := store.Create(recovery.Key{Project: port.Service().Project, Volume: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []recovery.Phase{recovery.Starting, recovery.Ready, recovery.Sleeping} {
		record, err = store.Update(record, phase)
		if err != nil {
			t.Fatal(err)
		}
	}
	return store, record, port
}

func cycleRequest(ctx context.Context, port *forward.Port, method string) (int, string) {
	req, err := http.NewRequestWithContext(ctx, method, "http://"+port.Address()+"/", nil)
	if err != nil {
		return 0, ""
	}
	req.Header.Set("X-Stackfork-Visit", "1")
	tr := &http.Transport{DisableKeepAlives: true}
	res, err := tr.RoundTrip(req)
	if err != nil {
		return 0, ""
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return 0, ""
	}
	return res.StatusCode, string(body)
}

// Only retry inert probes while the owner installs the next route.
func waitArmed(t *testing.T, ctx context.Context, port *forward.Port) {
	t.Helper()
	for {
		code, _ := cycleRequest(ctx, port, "GET")
		if code == 400 {
			return
		}
		if code != 0 || ctx.Err() != nil {
			t.Fatal("probe", code, ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
}

func TestVisitHTTPCycle(t *testing.T) {
	store, sleep, port := sleepingCounter(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var guests []*cycleGuest
	reaping, release := make(chan struct{}), make(chan struct{})
	second := make(chan struct{})
	launch := func(ctx context.Context, start recovery.Record, prior int64) (Guest, error) {
		saved, err := store.Load(sleep.Key)
		i := len(guests)
		if err != nil || saved != start || start.Generation != sleep.Generation+uint64(i)+1 || start.Phase != recovery.Starting || prior != int64(i+4) || i >= 2 {
			return nil, errors.New("wrong launch")
		}
		guest := &cycleGuest{total: prior}
		if i == 0 {
			guest.onReap = func() {
				close(reaping)
				select {
				case <-release:
				case <-t.Context().Done():
				}
			}
		} else {
			guest.onReap = func() { close(second) }
		}
		guests = append(guests, guest)
		return guest, nil
	}
	done := make(chan error, 1)
	go func() {
		total, err := ServeSleeping(ctx, store, port, sleep, 4, 10*time.Millisecond, launch)
		if err == nil && total != 6 {
			err = fmt.Errorf("total %d", total)
		}
		done <- err
	}()
	for i := 0; i <= 2; i++ {
		waitArmed(t, ctx, port)
		saved, err := store.Load(sleep.Key)
		if err != nil || saved.Phase != recovery.Sleeping || saved.Generation != sleep.Generation+uint64(i) {
			t.Fatal(saved, err)
		}
		if i == 2 {
			break
		}
		code, body := cycleRequest(ctx, port, "POST")
		if code != 200 || body != fmt.Sprintf(`{"visits":%d}`, i+5) {
			t.Fatal(code, body)
		}
		if i == 0 {
			select {
			case <-reaping:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if code, _ := cycleRequest(ctx, port, "GET"); code != 0 {
				t.Fatal("rearmed before reap", code)
			}
			close(release)
		} else {
			select {
			case <-second:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load(sleep.Key)
	if err != nil || saved.Phase != recovery.Stopped || saved.Generation != sleep.Generation+3 || len(guests) != 2 {
		t.Fatal(saved, err, len(guests))
	}
	for _, g := range guests {
		if !g.stopped || !g.reaped {
			t.Fatal("guest left running")
		}
	}
}

func TestVisitHTTPCycleFailure(t *testing.T) {
	for _, fault := range []string{"launch", "visit", "stop", "reap", "exit"} {
		t.Run(fault, func(t *testing.T) {
			store, sleep, port := sleepingCounter(t)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			guest := &cycleGuest{total: 4, fault: fault}
			calls := 0
			launch := func(context.Context, recovery.Record, int64) (Guest, error) {
				calls++
				if fault == "launch" {
					return nil, io.ErrUnexpectedEOF
				}
				return guest, nil
			}
			done := make(chan bool, 1)
			go func() {
				total, err := ServeSleeping(ctx, store, port, sleep, 4, 10*time.Millisecond, launch)
				done <- err != nil && total == 0
			}()
			waitArmed(t, ctx, port)
			code, _ := cycleRequest(ctx, port, "POST")
			if !<-done || ctx.Err() != nil || calls != 1 || guest.reaped != (fault != "launch") || guest.stopped != (fault == "stop" || fault == "reap") {
				t.Fatal("unsafe cleanup", calls, guest)
			}
			if (code == 200) != guest.stopped || (fault == "exit" && guest.total != 4) {
				t.Fatal("unexpected reply", code)
			}
			saved, err := store.Load(sleep.Key)
			if err != nil || saved.Phase != recovery.Stopped || saved.Generation != sleep.Generation+1 {
				t.Fatal(saved, err)
			}
		})
	}
}

func TestVisitHTTPCycleOwner(t *testing.T) {
	store, sleep, port := sleepingCounter(t)
	launch := func(context.Context, recovery.Record, int64) (Guest, error) {
		t.Fatal("unexpected launch")
		return nil, nil
	}
	foreign := sleep
	foreign.Project[0]++
	stale := sleep
	stale.Generation--
	for _, r := range []recovery.Record{foreign, stale} {
		if _, err := ServeSleeping(t.Context(), store, port, r, 4, time.Second, launch); err == nil {
			t.Fatal("wrong owner accepted")
		}
	}
	if saved, err := store.Load(sleep.Key); err != nil || saved != sleep {
		t.Fatal(saved, err)
	}
}

func TestVisitHTTPCycleExpiredBeforeJoin(t *testing.T) {
	store, sleep, port := sleepingCounter(t)
	gate, err := wake.Open(store, sleep.Key, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := cycle{gate: gate}
	route := forward.Route{Service: port.Service(), Generation: sleep.Generation + 1}
	handler, session, err := New(port, route, 4, c.visit)
	if err != nil {
		t.Fatal(err)
	}
	if err = gate.Arm(sleep, port, route, handler); err != nil {
		t.Fatal(err)
	}
	expired, expire := context.WithCancel(t.Context())
	expire()
	if _, code := session.begin(); code != 200 {
		t.Fatal(code)
	}
	if _, err = c.visit(expired); err == nil {
		t.Fatal("expired visit accepted")
	}
	session.finish(false)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, again, err := c.serve(ctx, session, 4, time.Second, nil)
	if ctx.Err() != nil || err == nil || again {
		t.Fatal("claim stranded after failed admission", ctx.Err(), err)
	}
}
