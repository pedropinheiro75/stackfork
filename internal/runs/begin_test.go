package runs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
