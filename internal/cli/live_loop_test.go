package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/live"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
)

// liveLoopFx is a repository with live mode on, one running instance with a
// pending Dockerfile change, and a fake Exec that blocks until released.
type liveLoopFx struct {
	state, legacy string
	execs         atomic.Int32
	entered       chan struct{}
	release       func()
}

func newLiveLoopFx(t *testing.T) *liveLoopFx {
	t.Helper()
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	release := make(chan struct{})
	f := &liveLoopFx{
		state: t.TempDir(), legacy: t.TempDir(),
		entered: make(chan struct{}, 4),
		release: sync.OnceFunc(func() { close(release) }),
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	inst := filepath.Join(f.state, "acme-web-feature-login")
	for p, body := range map[string]string{
		filepath.Join(root, ".git", "HEAD"):    "ref: refs/heads/feature-login\n",
		filepath.Join(root, "Dockerfile"):      "FROM scratch\n",
		filepath.Join(inst, "compose.json"):    fmt.Sprintf(`{"services":{"web":{"build":{"context":%q}}}}`, root),
		filepath.Join(inst, live.BaselineFile): `{"branch":"feature-login","digests":{}}`,
	} {
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{}
	if err := cfg.SetLive(root); err != nil {
		t.Fatal(err)
	}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	liveLoopSetup = func(l *live.Loop) {
		l.Every = 5 * time.Millisecond
		l.Admit = func(*config.Config, string) string { return "" } // the fixture sits outside a configured folder
		l.Now = func() time.Time {
			return time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC).Add(time.Duration(clock.Add(1)) * time.Second)
		}
		l.Sync = func(string, time.Duration) repos.SyncResult { return repos.SyncResult{} }
		l.Targets = func(string) ([]live.Target, error) {
			return []live.Target{{Main: root, Root: root, Project: "acme-web-feature-login", InstanceDir: inst, Branch: "feature-login", State: "running", NewBase: f.state}}, nil
		}
		l.Exec = func(context.Context, live.Target, live.Job) (live.RunResult, error) {
			f.execs.Add(1)
			f.entered <- struct{}{}
			<-release
			return live.RunResult{ID: 1, Outcome: runs.Succeeded}, nil
		}
	}
	t.Cleanup(func() { liveLoopSetup = nil })
	return f
}

func startDashboard(t *testing.T, f *liveLoopFx) (cancel context.CancelFunc, out *syncBuffer, done <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	out = &syncBuffer{}
	exited := make(chan struct{})
	port := strconv.Itoa(freePort(t))
	go func() {
		defer close(exited)
		code, err := cmdDashboard(ctx, out, &syncBuffer{}, []string{"--port", port}, f.state, f.legacy)
		if code != 0 || err != nil {
			t.Errorf("dashboard exit %d: %v", code, err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		f.release()
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			t.Error("dashboard did not exit during cleanup")
		}
	})
	waitForDashboardLine(t, out, exited, "listening on")
	return cancel, out, exited
}

func waitForDashboardLine(t *testing.T, out *syncBuffer, done <-chan struct{}, line string) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !strings.Contains(out.String(), line) {
		select {
		case <-done:
			t.Fatalf("dashboard exited before %q: %q", line, out.String())
		case <-deadline.C:
			t.Fatalf("missing %q: %q", line, out.String())
		case <-tick.C:
		}
	}
}

func TestDashboardLoopRunsOnceAndShutdownWaitsForTheLiveRun(t *testing.T) {
	f := newLiveLoopFx(t)
	cancelA, outA, doneA := startDashboard(t, f)
	select {
	case <-f.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("the loop never ran the pending change")
	}

	// A second dashboard on the same state runs no loop.
	cancelB, _, doneB := startDashboard(t, f)
	time.Sleep(300 * time.Millisecond)
	if f.execs.Load() != 1 {
		t.Fatalf("a second dashboard reconciled too: %d execs", f.execs.Load())
	}
	cancelB()
	select {
	case <-doneB:
	case <-time.After(5 * time.Second):
		t.Fatal("second dashboard did not stop")
	}

	cancelA()
	// Shutdown waits for proxy registration before reporting live work.
	// Start the hold interval only once it has reached that point.
	waitForDashboardLine(t, outA, doneA, "waiting for 1 running action(s)")
	select {
	case <-doneA:
		t.Fatal("shutdown must wait for the running live run")
	case <-time.After(300 * time.Millisecond):
	}
	f.release()
	select {
	case <-doneA:
	case <-time.After(3 * time.Second):
		t.Fatal("dashboard did not stop after the live run ended")
	}
	if live_held(f.state) {
		t.Fatal("the lock must be released at shutdown")
	}
}

func live_held(state string) bool {
	_, err := os.Stat(live.LockPath(state))
	if err != nil {
		return false
	}
	return heldLock(live.LockPath(state))
}
