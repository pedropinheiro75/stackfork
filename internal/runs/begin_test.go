package runs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/state"
)

func TestConcurrentBeginNamesOwner(t *testing.T) {
	lockWait = 100 * time.Millisecond
	dir := t.TempDir()
	a, err := Begin(dir, Meta{Command: "start-env", Trigger: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = Begin(dir, Meta{Command: "up", Trigger: "dashboard"})
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("err = %v, want ErrBusy", err)
	}
	if !strings.Contains(err.Error(), "run 1, start-env from cli") {
		t.Errorf("err = %q", err)
	}
	if _, e := os.Stat(filepath.Join(dir, "runs", "2.json")); e == nil {
		t.Error("refused Begin must write nothing")
	}
	a.Finish(nil)
	b, err := Begin(dir, Meta{Command: "up"})
	if err != nil || b.ID != 2 {
		t.Fatalf("after Finish: %v id %v", err, b)
	}
	b.Finish(nil)
}

func TestRetentionKeepsTwenty(t *testing.T) {
	dir := t.TempDir()
	for i := 1; i <= 21; i++ {
		r, err := Begin(dir, Meta{Command: "up"})
		if err != nil {
			t.Fatal(err)
		}
		if r.ID != i {
			t.Fatalf("id = %d, want %d", r.ID, i)
		}
		s := r.Step("s", "exec", "x")
		s.Start().Write([]byte("x"))
		s.End(nil, 0)
		r.Finish(nil)
	}
	if _, err := os.Stat(filepath.Join(dir, "runs", "1.json")); !os.IsNotExist(err) {
		t.Error("run 1 must be gone")
	}
	if _, err := os.Stat(filepath.Join(dir, "runs", "1")); !os.IsNotExist(err) {
		t.Error("run 1 log dir must be gone")
	}
	for _, p := range []string{"2.json", "21.json", "21/s.log"} {
		if _, err := os.Stat(filepath.Join(dir, "runs", p)); err != nil {
			t.Error(err)
		}
	}
}

// A caller that has the run lock already gives it to the run: nothing comes between, and
// it is free when the run ends, also when no run could begin.
func TestBeginTakesTheLockOfItsCaller(t *testing.T) {
	dir := t.TempDir()
	held, err := Hold(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Begin(dir, Meta{Command: "up", NoWait: true}); !errors.Is(err, ErrBusy) {
		t.Fatalf("somebody has the lock: %v", err)
	}
	if _, err := os.Stat(runsDir(dir)); !os.IsNotExist(err) {
		t.Errorf("runs is there before a run has the lock: %v", err)
	}
	r, err := Begin(dir, Meta{Command: "env", Held: held})
	if err != nil || r.ID != 1 || !Busy(dir) {
		t.Fatalf("%+v %v", r, err)
	}
	r.Finish(nil)
	if held, err = Hold(dir); err != nil {
		t.Fatalf("the run is over: %v", err)
	}
	if err := os.Chmod(runsDir(dir), 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(runsDir(dir), 0o700) })
	if _, err := Begin(dir, Meta{Command: "env", Held: held}); err == nil {
		t.Skip("this system writes there all the same")
	}
	if Busy(dir) {
		t.Error("nobody has a run, and the lock stays")
	}
}

// A removal takes what is in the directory first, then the file of the lock and the directory.
// Who waits puts nothing back meanwhile, goes on, and begins with a new instance.
func TestAcquireOutlastsARemoval(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "instance")
	old, err := Begin(dir, Meta{Command: "up"})
	if err != nil {
		t.Fatal(err)
	}
	old.Finish(nil)
	held, err := Hold(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(runsDir(dir)); err != nil {
		t.Fatal(err)
	}
	tries := 0
	var failed []error
	lock, err := acquire(dir, time.Now().Add(time.Minute), func(path string) (*state.Lock, error) {
		tries++
		if entries, err := os.ReadDir(dir); err != nil || len(entries) > 1 || len(entries) == 1 && entries[0].Name() != ".run.lock" {
			t.Errorf("try %d: %v %v, want at most the file of the lock", tries, entries, err)
		}
		if tries == 2 {
			held.Release() // first: Windows does not delete an open file
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}
		l, err := state.TryLock(path)
		if err != nil {
			failed = append(failed, err)
		}
		return l, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if tries != 3 || len(failed) != 2 || !errors.Is(failed[0], state.ErrLocked) || !errors.Is(failed[1], os.ErrNotExist) {
		t.Errorf("%d tries, failed with %v", tries, failed)
	}

	r, err := Begin(dir, Meta{Command: "start-env", Held: lock})
	if err != nil {
		t.Fatal(err)
	}
	if r.ID != 1 {
		t.Errorf("id = %d, want 1 in a new instance", r.ID)
	}
	if _, err := Begin(dir, Meta{Command: "up", NoWait: true}); !errors.Is(err, ErrBusy) {
		t.Errorf("a second run got in: %v", err)
	}
	r.Finish(nil)
	if Busy(dir) {
		t.Error("the run is over, and the lock stays")
	}
}

// A file has the place of the directory: no try can change that.
func TestAcquireNeedsADirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "instance")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Minute)
	_, err := acquire(path, deadline, func(string) (*state.Lock, error) {
		t.Error("it tried the lock without a directory")
		return nil, state.ErrLocked
	})
	if !errors.Is(err, syscall.ENOTDIR) || time.Now().After(deadline) {
		t.Errorf("err = %v, want ENOTDIR at once", err)
	}
}

// Only a missing directory or a held lock is worth another try, and only until the deadline.
func TestAcquireGivesUp(t *testing.T) {
	gone := &os.PathError{Op: "open", Path: ".run.lock", Err: os.ErrNotExist}
	later := func() time.Time { return time.Now().Add(time.Minute) }
	soon := func() time.Time { return time.Now().Add(120 * time.Millisecond) }
	never := func() time.Time { return time.Time{} } // NoWait
	for _, c := range []struct {
		name       string
		deadline   func() time.Time
		lock, want error
		once       bool
	}{
		{"another error", later, syscall.EINVAL, syscall.EINVAL, true},
		{"no directory, no wait", never, gone, gone, true},
		{"busy, no wait", never, state.ErrLocked, ErrBusy, true},
		{"no directory until the end", soon, gone, gone, false},
		{"busy until the end", soon, state.ErrLocked, ErrBusy, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tries, deadline := 0, c.deadline()
			lock, err := acquire(t.TempDir(), deadline, func(string) (*state.Lock, error) {
				tries++
				return nil, c.lock
			})
			if lock != nil || !errors.Is(err, c.want) {
				t.Fatalf("lock %v, err = %v, want %v", lock, err, c.want)
			}
			if c.once && tries != 1 {
				t.Errorf("%d tries, want 1", tries)
			}
			if !c.once && !time.Now().After(deadline) {
				t.Error("it gave up before the deadline")
			}
		})
	}
}

// The file of the lock can never open here. Begin says so, after its wait or at once.
func TestBeginNamesALastingError(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "gone", "lock"), lockPath(dir)); err != nil {
		t.Skip("no symbolic links:", err)
	}
	wait := lockWait
	t.Cleanup(func() { lockWait = wait })
	for _, noWait := range []bool{false, true} {
		lockWait = 100 * time.Millisecond
		if noWait {
			lockWait = time.Minute
		}
		start := time.Now()
		_, err := Begin(dir, Meta{Command: "up", NoWait: noWait})
		if !errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrBusy) {
			t.Errorf("no wait %v: err = %v, want the missing directory", noWait, err)
		}
		if waited := time.Since(start) >= lockWait; waited == noWait {
			t.Errorf("no wait %v: it took %s", noWait, time.Since(start))
		}
	}
	if _, err := os.Stat(runsDir(dir)); !os.IsNotExist(err) {
		t.Errorf("a Begin without the lock made runs: %v", err)
	}
}

func TestBeginSweepsDeadRunning(t *testing.T) {
	dir := t.TempDir()
	// A run that was never finished and whose lock is free: process died.
	dead, _ := newRun(dir, Meta{Command: "start-env"}, 1)
	startAbandoned(t, dead.Step("a", "exec", "x"))
	dead.Step("b", "exec", "x")
	// It wrote its last line four hours ago. Nobody knows more about its end.
	last := time.Now().Add(-4 * time.Hour).Truncate(time.Second)
	dead.StartedAt = last.Add(-time.Minute)
	if err := dead.save(); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"1.json", "1/" + logFileName("a", 1)} {
		if err := os.Chtimes(filepath.Join(runsDir(dir), f), last, last); err != nil {
			t.Fatal(err)
		}
	}

	r, err := Begin(dir, Meta{Command: "up"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Finish(nil)
	if r.ID != 2 {
		t.Fatalf("id = %d", r.ID)
	}
	got := readRun(t, dir, 1)
	if got.Outcome != Interrupted || !got.EndedAt.Equal(last) {
		t.Fatalf("outcome = %s ended %v, want %v", got.Outcome, got.EndedAt, last)
	}
	if got.Steps[0].State != Failed || got.Steps[0].Reason != "interrupted" || got.Steps[1].State != Pending {
		t.Errorf("steps = %+v %+v", got.Steps[0], got.Steps[1])
	}
}
