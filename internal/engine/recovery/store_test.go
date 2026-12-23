//go:build linux || darwin

package recovery

import (
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

var key = Key{Project: sha256.Sum256([]byte("test project")), Volume: 1}

func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func openStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Error(err)
		}
	})
	return s
}

func TestBootIntent(t *testing.T) {
	for _, phase := range []Phase{Stopped, Sleeping, Starting, Ready} {
		dir := privateDir(t)
		s := openStore(t, dir)
		r, err := s.Create(key)
		if err != nil {
			t.Fatal(err)
		}
		if phase != Stopped {
			r, err = s.Update(r, Starting)
			if err != nil {
				t.Fatal(err)
			}
			if phase != Starting {
				r, err = s.Update(r, phase)
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		// A synced but uncommitted replacement cannot change the intent.
		pending := filepath.Join(dir, "pending")
		if err := os.WriteFile(pending, encode(Record{key, 91, Starting}), 0600); err != nil {
			t.Fatal(err)
		}
		s = openStore(t, dir)
		got, err := s.Recover(key)
		if err != nil {
			t.Fatal(err)
		}
		want := r
		if phase == Ready || phase == Starting {
			want.Phase = Starting
			want.Generation++
		}
		if got != want {
			t.Fatalf("phase %d: got %+v, want %+v", phase, got, want)
		}
		if _, err := os.Lstat(pending); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("stale temporary file")
		}
		if got.Phase == Starting {
			if _, err := s.Update(r, Ready); !errors.Is(err, ErrStale) {
				t.Fatal("accepted previous boot", err)
			}
		}
	}
}

func TestCompareAndCommit(t *testing.T) {
	dir := privateDir(t)
	s := openStore(t, dir)
	if other, err := Open(dir); err == nil {
		other.Close()
		t.Fatal("duplicate writer")
	}
	prev, err := s.Create(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Update(prev, Ready); !errors.Is(err, ErrInvalid) {
		t.Fatal("ready without start", err)
	}
	results := make(chan error, 8)
	for range cap(results) {
		go func() { _, err := s.Update(prev, Starting); results <- err }()
	}
	success := 0
	for range cap(results) {
		if err := <-results; err == nil {
			success++
		} else if !errors.Is(err, ErrStale) {
			t.Fatal(err)
		}
	}
	if success != 1 {
		t.Fatal("commits", success)
	}
	started, err := s.Load(key)
	if err != nil || started.Generation != 2 || started.Phase != Starting {
		t.Fatal("start", err)
	}
	if _, err := s.Update(started, Starting); !errors.Is(err, ErrInvalid) {
		t.Fatal("duplicate start", err)
	}
	sleep, err := s.Update(started, Sleeping)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(started, Ready); !errors.Is(err, ErrStale) {
		t.Fatal("late ready", err)
	}
	stopped, err := s.Update(sleep, Stopped)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Recover(key); err != nil || got != stopped {
		t.Fatal("woke stopped job", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(stopped, Starting); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
}

func TestRejectForeignOrDamagedState(t *testing.T) {
	dir := privateDir(t)
	s := openStore(t, dir)
	if _, err := s.Recover(key); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("created missing record")
	}
	if _, err := s.Create(Key{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	r, err := s.Create(key)
	if err != nil {
		t.Fatal(err)
	}
	other := Key{Project: sha256.Sum256([]byte("other")), Volume: key.Volume}
	if _, err := s.Create(other); !errors.Is(err, os.ErrExist) {
		t.Fatal("changed owner", err)
	}
	if _, err := s.Load(other); !errors.Is(err, ErrInvalid) {
		t.Fatal("foreign owner", err)
	}
	path := s.path(key)
	b := encode(r)
	b[10] ^= 1
	for _, data := range [][]byte{b, b[:12], append(encode(r), 1), encode(Record{key, 1, 255}), encode(Record{key, 0, Starting}), encode(Record{other, 1, Ready})} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Recover(key); !errors.Is(err, ErrInvalid) {
			t.Fatal("bad record", err)
		}
	}
	if err := os.WriteFile(path, encode(Record{key, ^uint64(0), Ready}), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Recover(key); !errors.Is(err, ErrInvalid) {
		t.Fatal("wrapped generation", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(key); !errors.Is(err, ErrInvalid) {
		t.Fatal("open permissions", err)
	}
}

func TestRefuseRedirects(t *testing.T) {
	dir := privateDir(t)
	s := openStore(t, dir)
	r, err := s.Create(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(s.path(key), filepath.Join(dir, "pending")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Update(r, Starting); !errors.Is(err, os.ErrExist) {
		t.Fatal(err)
	}
	if got, err := s.Load(key); err != nil || got != r {
		t.Fatal("changed committed state")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if bad, err := Open(dir); !errors.Is(err, ErrInvalid) {
		if bad != nil {
			bad.Close()
		}
		t.Fatal("accepted redirected pending file", err)
	}
}

func TestRecoverLaunch(t *testing.T) {
	for _, phase := range []Phase{Stopped, Sleeping, Starting, Ready} {
		s := openStore(t, privateDir(t))
		r, err := s.Create(key)
		if err != nil {
			t.Fatal(err)
		}
		if phase != Stopped {
			r, err = s.Update(r, Starting)
			if err != nil {
				t.Fatal(err)
			}
			if phase != Starting {
				r, err = s.Update(r, phase)
				if err != nil {
					t.Fatal(err)
				}
			}
		}
		got, err := s.RecoverLaunch(r)
		if phase == Sleeping || phase == Stopped {
			if err != ErrInvalid || got != (Record{}) {
				t.Fatal("restarted inactive project", got, err)
			}
			continue
		}
		want := r
		want.Generation++
		want.Phase = Starting
		if got != want || err != nil {
			t.Fatal("wrong recovered launch", got, err)
		}
		if _, err := s.RecoverLaunch(r); err != ErrStale {
			t.Fatal("reused recovery", err)
		}
		stopped, err := s.Update(got, Stopped)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.RecoverLaunch(got); err != ErrStale {
			t.Fatal("overwrote stop", err)
		}
		if saved, err := s.Load(key); saved != stopped || err != nil {
			t.Fatal(saved, err)
		}
	}
}

func TestStopArmed(t *testing.T) {
	dir := privateDir(t)
	s := openStore(t, dir)
	initial, err := s.Create(key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.StopArmed(initial); err != ErrInvalid {
		t.Fatal("accepted stop without sleep", err)
	}
	start, err := s.Update(initial, Starting)
	if err != nil {
		t.Fatal(err)
	}
	sleep, err := s.Update(start, Sleeping)
	if err != nil {
		t.Fatal(err)
	}
	stale := sleep
	stale.Generation--
	if _, err := s.StopArmed(stale); err != ErrStale {
		t.Fatal("stale stop", err)
	}
	want := sleep
	want.Phase = Stopped
	want.Generation++
	if got, err := s.StopArmed(sleep); err != nil || got != want {
		t.Fatal("wrong stopped record", got, err)
	}
	if _, err := s.StopArmed(sleep); err != ErrStale {
		t.Fatal("repeated stop", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, dir)
	if got, err := s.Recover(key); err != nil || got != want {
		t.Fatal("stop did not survive reopen", got, err)
	}
	exhausted := Record{key, ^uint64(0), Sleeping}
	if err := os.WriteFile(s.path(key), encode(exhausted), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StopArmed(exhausted); err != ErrInvalid {
		t.Fatal("generation wrapped", err)
	}
	if got, err := s.Load(key); err != nil || got != exhausted {
		t.Fatal("changed exhausted record", got, err)
	}
}

func TestOpenCommitted(t *testing.T) {
	dir := privateDir(t)
	s := openStore(t, dir)
	if other, err := OpenCommitted(dir); err == nil {
		other.Close()
		t.Fatal("second writer")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(dir, "pending")
	data := encode(Record{key, 4, Stopped})
	if err := os.WriteFile(pending, data, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenCommitted(dir); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted pending stop", err)
	}
	if got, err := os.ReadFile(pending); err != nil || string(got) != string(data) {
		t.Fatal("changed pending stop", err)
	}
	// The refused open released the lock. Only ordinary Open may discard.
	s = openStore(t, dir)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := OpenCommitted(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}
