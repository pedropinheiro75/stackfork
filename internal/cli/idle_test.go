package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

func TestIdleCLI(t *testing.T) {
	_, _, project, flags, _ := worktreeFixture(t)
	dir := filepath.Join(flags[1], project)
	run := func(ok bool, args ...string) state.Idle {
		t.Helper()
		_, stderr, code := runCLI(t, append(append(flags, "--instance", project, "idle"), args...)...)
		if ok != (code == 0) {
			t.Fatalf("idle %v: code %d, %s", args, code, stderr)
		}
		p, err := state.ReadIdle(dir)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if run(true).Minutes != 0 || run(true, "on").Minutes != 30 || run(true, "on", "5").Minutes != 5 {
		t.Error("incorrect timeout")
	}
	run(false, "on", "-1")
	run(false, "active")
	if !run(true, "pin").Pinned || run(true, "unpin").Pinned {
		t.Error("pin")
	}
	if run(true, "active", "5").Until <= time.Now().Unix() {
		t.Error("no protection")
	}
	if run(true, "off").Minutes != 0 {
		t.Error("still enabled")
	}
}

// A stale route must never start the replacements left by a recreate, or
// start anything after a manual stop, even if the original URL is cached.
func TestIdleWakeChecksContainerAndIntent(t *testing.T) {
	_, _, project, flags, log := worktreeFixture(t)
	dir := filepath.Join(flags[1], project)
	state.SetWantRunning(dir, true)
	m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	p := state.Idle{Minutes: 30, Containers: []string{"original"}, Snapshot: m.ConfigSHA256}
	if err := p.Save(dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_FAKE_STATUS", `{"ID":"different","Service":"web","State":"exited"}`)
	if err := lifecycle.IdleTransition(t.Context(), dir, true, time.Time{}); err == nil || !strings.Contains(err.Error(), "containers changed") {
		t.Fatalf("replacement: %v", err)
	}
	if _, stderr, code := runCLI(t, append(flags, "--instance", project, "down")...); code != 0 {
		t.Fatalf("down: %s", stderr)
	}
	after, err := state.ReadIdle(dir)
	if err != nil || after.Sleeping() || after.Minutes != 30 {
		t.Fatalf("stop discarded policy or kept sleep intent: %+v, %v", after, err)
	}
	if err := lifecycle.IdleTransition(t.Context(), dir, true, time.Time{}); err == nil {
		t.Fatal("woke a stopped environment")
	}
	if strings.Contains(readLog(t, log), " start --wait") {
		t.Fatal("unexpected compose start")
	}
}
