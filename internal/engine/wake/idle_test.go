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
