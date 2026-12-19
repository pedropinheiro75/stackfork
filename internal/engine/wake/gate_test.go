//go:build darwin || linux

package wake

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func journal(t *testing.T, dir string) *recovery.Store {
	t.Helper()
	check(t, os.Chmod(dir, 0700))
	s, err := recovery.Open(dir)
	check(t, err)
	t.Cleanup(func() {
		if err := s.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Error(err)
		}
	})
	return s
}

func project(t *testing.T, s *recovery.Store, id byte) (*Gate, recovery.Record) {
	t.Helper()
	k := recovery.Key{Project: [32]byte{id}, Volume: uint32(id)}
	r, err := s.Create(k)
	check(t, err)
	r, err = s.Update(r, recovery.Starting)
	check(t, err)
	sleep, err := s.Update(r, recovery.Sleeping)
	check(t, err)
	g, err := Open(s, k, 5*time.Second)
	check(t, err)
	return g, sleep
}

func start(t *testing.T, g *Gate) recovery.Record {
	t.Helper()
	r, first, err := g.Join(t.Context())
	check(t, err)
	if !first || r.Phase != recovery.Starting {
		t.Fatal("missing startup reservation")
	}
	return r
}

func TestSharedLaunch(t *testing.T) {
	dir := t.TempDir()
	s := journal(t, dir)
	g, sleep := project(t, s, 1)
	peer, other := project(t, s, 2)
	peerStart := start(t, peer)
	check(t, peer.Ready(peerStart))
	var joined, finished sync.WaitGroup
	var launches, served atomic.Int32
	for range 12 {
		joined.Add(1)
		finished.Go(func() {
			r, first, err := g.Join(t.Context())
			if err != nil || r.Phase != recovery.Starting || r.Generation != sleep.Generation+1 || r.Key != sleep.Key {
				t.Error("wrong reservation", r, err)
			}
			if first {
				launches.Add(1)
			}
			joined.Done()
			if err := g.Dispatch(t.Context(), func(_ context.Context, got recovery.Record) error {
				saved, err := s.Load(sleep.Key)
				if err != nil || got != saved || got.Generation != r.Generation || got.Phase != recovery.Ready {
					t.Error("dispatch without committed readiness", got, err)
				}
				served.Add(1)
				return nil
			}); err != nil {
				t.Error(err)
			}
		})
	}
	joined.Wait()
	if launches.Load() != 1 || served.Load() != 0 {
		t.Fatal("duplicate launch or premature service")
	}
	if err := g.Ready(peerStart); err != recovery.ErrStale {
		t.Fatal("wrong owner", err)
	}
	r, err := s.Load(sleep.Key)
	check(t, err)
	check(t, g.Ready(r))
	finished.Wait()
	if served.Load() != 12 {
		t.Fatal(served.Load())
	}
	check(t, g.Sleep())
	check(t, peer.Dispatch(t.Context(), func(_ context.Context, got recovery.Record) error {
		if got.Key != other.Key {
			t.Fatal("wrong peer")
		}
		return nil
	}))
	check(t, peer.Stop())
	check(t, s.Close())
	s = journal(t, dir)
	for k, phase := range map[recovery.Key]recovery.Phase{sleep.Key: recovery.Sleeping, other.Key: recovery.Stopped} {
		got, err := s.Recover(k)
		check(t, err)
		if got.Phase != phase {
			t.Fatal("automatic restart", got)
		}
	}
	if _, err := Open(s, other.Key, time.Second); err != recovery.ErrNotSleeping {
		t.Fatal("manual stop ignored", err)
	}
	fresh, err := Open(s, sleep.Key, time.Second)
	check(t, err)
	current := start(t, fresh)
	if err := fresh.Ready(r); err != recovery.ErrStale {
		t.Fatal("old readiness", err)
	}
	check(t, fresh.Ready(current))
	check(t, fresh.Stop())
}

func TestStopDuringRequest(t *testing.T) {
	for _, ready := range []bool{false, true} {
		s := journal(t, t.TempDir())
		g, sleep := project(t, s, 1)
		r := start(t, g)
		in := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			done <- g.Dispatch(t.Context(), func(ctx context.Context, _ recovery.Record) error {
				close(in)
				<-ctx.Done()
				saved, err := s.Load(sleep.Key)
				if err != nil || saved.Phase != recovery.Stopped {
					t.Error("cancel before durable stop", err)
				}
				return ctx.Err()
			})
		}()
		if ready {
			check(t, g.Ready(r))
			<-in
		}
		check(t, g.Stop())
		if err := <-done; err != context.Canceled {
			t.Fatal(err)
		}
		if !ready {
			select {
			case <-in:
				t.Fatal("stopped request reached service")
			default:
			}
		}
		if err := g.Ready(r); err == nil {
			t.Fatal("published after stop")
		}
		if _, _, err := g.Join(t.Context()); err == nil {
			t.Fatal("admitted after stop")
		}
	}
}

func TestFailureAndTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := journal(t, t.TempDir())
		g, r := project(t, s, 1)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, _, err := g.Join(ctx); err != context.Canceled {
			t.Fatal(err)
		}
		pending := start(t, g)
		noCall := func(context.Context, recovery.Record) error { t.Fatal("premature service"); return nil }
		if err := g.Dispatch(ctx, noCall); err != context.Canceled {
			t.Fatal(err)
		}
		if _, first, err := g.Join(t.Context()); err != nil || first {
			t.Fatal("caller cancelled shared launch", err)
		}
		if err := g.Dispatch(t.Context(), noCall); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if err := g.Ready(pending); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		saved, err := s.Load(r.Key)
		check(t, err)
		if saved.Phase != recovery.Stopped {
			t.Fatal("failed reservation still active")
		}
	})
}

func TestStaleAndFailedWrites(t *testing.T) {
	s := journal(t, t.TempDir())
	g, r := project(t, s, 1)
	foreign := r.Key
	foreign.Project[0]++
	if _, err := Open(s, foreign, time.Second); err != recovery.ErrInvalid {
		t.Fatal(err)
	}
	old, err := Open(s, r.Key, time.Second)
	check(t, err)
	pending := start(t, g)
	if _, _, err := old.Join(t.Context()); err != recovery.ErrStale {
		t.Fatal("competing launch", err)
	}
	if err := old.Stop(); err != recovery.ErrStale {
		t.Fatal("stale stop", err)
	}
	check(t, s.Close())
	if err := g.Ready(pending); !errors.Is(err, os.ErrClosed) {
		t.Fatal("ignored failed write", err)
	}
	if err := g.Stop(); !errors.Is(err, os.ErrClosed) {
		t.Fatal("lost failure", err)
	}
	select {
	case <-g.Done():
	default:
		t.Fatal("launch not cancelled")
	}
}

func TestSupersededReady(t *testing.T) {
	s := journal(t, t.TempDir())
	g, r := project(t, s, 1)
	noCall := func(context.Context, recovery.Record) error { t.Fatal("unexpected dispatch"); return nil }
	if err := g.Dispatch(t.Context(), noCall); err != recovery.ErrInvalid {
		t.Fatal(err)
	}
	pending := start(t, g)
	check(t, g.Ready(pending))
	current, err := s.Load(r.Key)
	check(t, err)
	_, err = s.Update(current, recovery.Stopped)
	check(t, err)
	if err := g.Dispatch(t.Context(), noCall); err != recovery.ErrStale {
		t.Fatal("stale readiness", err)
	}
}

func TestStopAfterSleep(t *testing.T) {
	s := journal(t, t.TempDir())
	g, r := project(t, s, 1)
	check(t, g.Ready(start(t, g)))
	check(t, g.Sleep())
	check(t, g.Stop())
	got, err := s.Load(r.Key)
	if err != nil || got.Phase != recovery.Stopped {
		t.Fatal(got, err)
	}
}

func TestDispatchReadFailure(t *testing.T) {
	dir := t.TempDir()
	s := journal(t, dir)
	g, sleep := project(t, s, 1)
	check(t, g.Ready(start(t, g)))
	files, err := filepath.Glob(filepath.Join(dir, "volume-*"))
	check(t, err)
	if len(files) != 1 {
		t.Fatal("expected one saved record")
	}
	check(t, os.Chmod(files[0], 0644))
	calls := 0
	serve := func(context.Context, recovery.Record) error { calls++; return nil }
	if err := g.Dispatch(t.Context(), serve); err != recovery.ErrInvalid || calls != 0 {
		t.Fatal("admitted without verification", err)
	}
	select {
	case <-g.Done():
		t.Fatal("one read failure retired the launch")
	default:
	}
	check(t, os.Chmod(files[0], 0600))
	check(t, g.Dispatch(t.Context(), serve))
	if calls != 1 {
		t.Fatal("missing service after recovery")
	}
	check(t, g.Stop())
	saved, err := s.Load(sleep.Key)
	if err != nil || saved.Phase != recovery.Stopped {
		t.Fatal("manual stop lost", saved, err)
	}
}

func TestWriteFailureClosesAdmission(t *testing.T) {
	for _, ready := range []bool{false, true} {
		dir := t.TempDir()
		s := journal(t, dir)
		g, r := project(t, s, 1)
		phase := recovery.Sleeping
		if ready {
			check(t, g.Ready(start(t, g)))
			phase = recovery.Ready
		}
		// Occupy the temporary name so the exclusive create fails.
		pending := filepath.Join(dir, "pending")
		check(t, os.WriteFile(pending, nil, 0600))
		var err error
		if ready {
			err = g.Sleep()
		} else {
			_, _, err = g.Join(t.Context())
		}
		if !errors.Is(err, os.ErrExist) {
			t.Fatal("lost write error", err)
		}
		check(t, os.Remove(pending))
		if _, _, err := g.Join(t.Context()); !errors.Is(err, os.ErrExist) {
			t.Fatal("admitted after failed write", err)
		}
		saved, err := s.Load(r.Key)
		if err != nil || saved.Phase != phase {
			t.Fatal("lost committed phase", saved, err)
		}
	}
}

func TestInterruptedWake(t *testing.T) {
	for _, ready := range []bool{false, true} {
		dir := t.TempDir()
		s := journal(t, dir)
		g, sleep := project(t, s, 1)
		peer, other := project(t, s, 2)
		check(t, peer.Stop())
		other.Phase = recovery.Stopped
		r := start(t, g)
		if ready {
			check(t, g.Ready(r))
			r.Phase = recovery.Ready
		}
		g.Interrupt()
		if err := g.Ready(r); err != context.Canceled {
			t.Fatal(err)
		}
		if err := g.Dispatch(t.Context(), func(context.Context, recovery.Record) error { t.Fatal("old dispatch"); return nil }); err != context.Canceled {
			t.Fatal(err)
		}
		check(t, s.Close())
		s = journal(t, dir)
		if got, err := s.Load(sleep.Key); err != nil || got != r {
			t.Fatal(got, err)
		}
		got, err := s.Recover(sleep.Key)
		if err != nil || got.Generation != r.Generation+1 || got.Phase != recovery.Starting {
			t.Fatal(got, err)
		}
		if got, err := s.Recover(other.Key); err != nil || got != other {
			t.Fatal(got, err)
		}
	}
}

func TestInterruptKeepsWriteFailure(t *testing.T) {
	dir := t.TempDir()
	s := journal(t, dir)
	g, _ := project(t, s, 1)
	r := start(t, g)
	check(t, os.WriteFile(filepath.Join(dir, "pending"), nil, 0600))
	if err := g.Stop(); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	g.Interrupt()
	if err := g.Stop(); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	if saved, err := s.Load(r.Key); err != nil || saved != r {
		t.Fatal(saved, err)
	}
}

func TestInterruptedSleeperRejectsLateStop(t *testing.T) {
	for _, started := range []bool{false, true} {
		s := journal(t, t.TempDir())
		g, r := project(t, s, 1)
		if started {
			check(t, g.Ready(start(t, g)))
			check(t, g.Sleep())
			r.Generation++
		}
		g.Interrupt()
		if err := g.Stop(); err != context.Canceled {
			t.Fatal("accepted stop from interrupted gate", err)
		}
		if saved, err := s.Load(r.Key); err != nil || saved != r {
			t.Fatal(saved, err)
		}
	}
}
