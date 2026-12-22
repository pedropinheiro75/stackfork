//go:build darwin || linux

package wake

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

func TestIdleClock(t *testing.T) {
	s := journal(t, t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		g, _ := project(t, s, 1)
		r := start(t, g)
		tick := func(want bool) {
			t.Helper()
			slept, err := g.SleepIfIdle(time.Minute)
			if slept != want || err != nil {
				t.Fatal("sleep decision", slept, err)
			}
		}
		tick(false)
		check(t, g.Ready(r))
		if ok, err := g.SleepIfIdle(0); ok || err != recovery.ErrInvalid {
			t.Fatal("accepted zero delay", ok, err)
		}
		time.Sleep(time.Minute - 1)
		tick(false)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		request := func(ctx context.Context) {
			if err := g.Dispatch(ctx, func(ctx context.Context, _ recovery.Record) error {
				<-ctx.Done()
				return ctx.Err()
			}); err != context.Canceled {
				t.Error("cancelled dispatch", err)
			}
		}
		go request(ctx)
		release := make(chan struct{})
		go func() {
			if err := g.Dispatch(t.Context(), func(context.Context, recovery.Record) error {
				<-release
				return nil
			}); err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()
		time.Sleep(2 * time.Minute)
		tick(false)
		close(release)
		synctest.Wait()
		time.Sleep(time.Minute)
		tick(false)
		cancel()
		synctest.Wait()
		time.Sleep(time.Minute - 1)
		tick(false)
		// Neither a refused dispatch nor an observation moves the deadline.
		if err := g.Dispatch(ctx, func(context.Context, recovery.Record) error {
			t.Fatal("dispatched a cancelled request")
			return nil
		}); err != context.Canceled {
			t.Fatal(err)
		}
		check(t, g.Observe(t.Context(), func(context.Context, recovery.Record) error { return nil }))
		time.Sleep(1)
		tick(true)
		saved, err := s.Load(r.Key)
		check(t, err)
		if saved.Phase != recovery.Sleeping || saved.Generation != r.Generation {
			t.Fatal("incorrect sleep record", saved)
		}
		check(t, g.Stop())
		if ok, err := g.SleepIfIdle(time.Minute); ok || err != context.Canceled {
			t.Fatal("sleep overrode stop", ok, err)
		}
		saved, err = s.Load(r.Key)
		check(t, err)
		if saved.Phase != recovery.Stopped {
			t.Fatal("lost manual stop")
		}
	})
}

func TestIdleWriteFailure(t *testing.T) {
	dir := t.TempDir()
	s := journal(t, dir)
	synctest.Test(t, func(t *testing.T) {
		g, _ := project(t, s, 1)
		check(t, g.Ready(start(t, g)))
		ready, err := s.Load(g.record.Key)
		check(t, err)
		time.Sleep(time.Minute)
		check(t, os.WriteFile(filepath.Join(dir, "pending"), nil, 0600))
		if ok, err := g.SleepIfIdle(time.Minute); ok || err == nil {
			t.Fatal("sleep without a successful save")
		}
		select {
		case <-g.Done():
		default:
			t.Fatal("failed save left admission open")
		}
		if got, err := s.Load(ready.Key); err != nil || got != ready {
			t.Fatal("lost ready record", got, err)
		}
	})
}

func TestIdleStaleLaunch(t *testing.T) {
	s := journal(t, t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		g, _ := project(t, s, 1)
		r := start(t, g)
		check(t, g.Ready(r))
		g.Interrupt()
		next, err := s.Recover(r.Key)
		check(t, err)
		time.Sleep(time.Minute)
		if ok, err := g.SleepIfIdle(time.Minute); ok || err != context.Canceled {
			t.Fatal("interrupted launch could sleep", ok, err)
		}
		if got, err := s.Load(r.Key); err != nil || got != next {
			t.Fatal("replaced new generation", got, err)
		}
	})
}

func TestIdleDuringObservation(t *testing.T) {
	s := journal(t, t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		g, _ := project(t, s, 1)
		r := start(t, g)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := g.Dispatch(ctx, func(context.Context, recovery.Record) error {
			t.Fatal("cancelled request ran")
			return nil
		}); err != context.Canceled {
			t.Fatal(err)
		}
		check(t, g.Ready(r))
		observed := make(chan error, 1)
		go func() {
			observed <- g.Observe(t.Context(), func(ctx context.Context, _ recovery.Record) error {
				<-ctx.Done()
				return ctx.Err()
			})
		}()
		synctest.Wait()
		time.Sleep(time.Minute)
		if slept, err := g.SleepIfIdle(time.Minute); !slept || err != nil {
			t.Fatal("observation held the gate open", slept, err)
		}
		if err := <-observed; err != context.Canceled {
			t.Fatal("observation survived sleep", err)
		}
	})
}

func TestPublishStart(t *testing.T) {
	s := journal(t, t.TempDir())
	rec, err := s.Create(recovery.Key{Project: [32]byte{1}, Volume: 1})
	check(t, err)
	reject := func(s *recovery.Store, r recovery.Record, want error) {
		t.Helper()
		if g, err := PublishStart(s, r); g != nil || err != want {
			t.Fatal("unexpected publication", g, err)
		}
	}
	reject(s, rec, recovery.ErrInvalid)
	rec, err = s.Update(rec, recovery.Starting)
	check(t, err)
	reject(nil, rec, recovery.ErrInvalid)
	other := rec
	other.Generation++
	reject(s, other, recovery.ErrStale)
	other = rec
	other.Project[0]++
	reject(s, other, recovery.ErrInvalid)
	synctest.Test(t, func(t *testing.T) {
		g, err := PublishStart(s, rec)
		check(t, err)
		reject(s, rec, recovery.ErrStale)
		ready := rec
		ready.Phase = recovery.Ready
		reject(s, ready, recovery.ErrInvalid)
		if got, first, err := g.Join(t.Context()); first || got != ready || err != nil {
			t.Fatal("published launch reserved again", got, first, err)
		}
		time.Sleep(time.Second - 1)
		if slept, err := g.SleepIfIdle(time.Second); slept || err != nil {
			t.Fatal("early sleep", slept, err)
		}
		check(t, g.Observe(t.Context(), func(_ context.Context, got recovery.Record) error {
			if got != ready {
				t.Fatal("wrong launch", got)
			}
			return nil
		}))
		time.Sleep(1)
		if slept, err := g.SleepIfIdle(time.Second); !slept || err != nil {
			t.Fatal("missed idle sleep", slept, err)
		}
		pending, err := Open(s, rec.Key, time.Second)
		check(t, err)
		defer pending.Interrupt()
		check(t, g.Stop())
		if _, first, err := pending.Join(t.Context()); first || err != recovery.ErrStale {
			t.Fatal("stale wake won over stop", first, err)
		}
		stopped := rec
		stopped.Phase = recovery.Stopped
		if got, err := s.Load(rec.Key); got != stopped || err != nil {
			t.Fatal("lost manual stop", got, err)
		}
	})
	check(t, s.Close())
	reject(s, rec, os.ErrClosed)
}

func TestSinglePublisher(t *testing.T) {
	s := journal(t, t.TempDir())
	r, err := s.Create(recovery.Key{Project: [32]byte{1}, Volume: 1})
	check(t, err)
	r, err = s.Update(r, recovery.Starting)
	check(t, err)
	type result struct {
		g   *Gate
		err error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			g, err := PublishStart(s, r)
			results <- result{g, err}
		}()
	}
	a, b := <-results, <-results
	if a.g == nil {
		a, b = b, a
	}
	if a.g == nil || a.err != nil || b.g != nil || b.err != recovery.ErrStale {
		t.Fatal("expected exactly one publisher", a.err, b.err)
	}
	check(t, a.g.Stop())
}

func TestPublishedRequestCancellation(t *testing.T) {
	s := journal(t, t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		for i, stop := range []bool{false, true} {
			r, err := s.Create(recovery.Key{Project: [32]byte{byte(i + 1)}, Volume: uint32(i + 1)})
			check(t, err)
			r, err = s.Update(r, recovery.Starting)
			check(t, err)
			g, err := PublishStart(s, r)
			check(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			entered := make(chan struct{})
			go func() {
				done <- g.Dispatch(ctx, func(ctx context.Context, _ recovery.Record) error {
					close(entered)
					<-ctx.Done()
					return ctx.Err()
				})
			}()
			<-entered
			tick := func(want bool) {
				t.Helper()
				if slept, err := g.SleepIfIdle(time.Minute); slept != want || err != nil {
					t.Fatal("sleep decision", slept, err)
				}
			}
			time.Sleep(2 * time.Minute)
			tick(false)
			if stop {
				check(t, g.Stop())
			} else {
				cancel()
			}
			if err := <-done; err != context.Canceled {
				t.Fatal("request survived cancellation", err)
			}
			if stop {
				r.Phase = recovery.Stopped
				if saved, err := s.Load(r.Key); saved != r || err != nil {
					t.Fatal("lost manual stop", saved, err)
				}
			} else {
				time.Sleep(time.Minute - 1)
				tick(false)
				time.Sleep(1)
				tick(true)
			}
		}
	})
}
