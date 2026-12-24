package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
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
	if err := lifecycle.IdleTransition(t.Context(), dir, lifecycle.IdleWake, time.Time{}); err == nil || !strings.Contains(err.Error(), "containers changed") {
		t.Fatalf("replacement: %v", err)
	}
	if _, stderr, code := runCLI(t, append(flags, "--instance", project, "down")...); code != 0 {
		t.Fatalf("down: %s", stderr)
	}
	after, err := state.ReadIdle(dir)
	if err != nil || after.Sleeping() || after.Minutes != 30 {
		t.Fatalf("stop discarded policy or kept sleep intent: %+v, %v", after, err)
	}
	if err := lifecycle.IdleTransition(t.Context(), dir, lifecycle.IdleWake, time.Time{}); err == nil {
		t.Fatal("woke a stopped environment")
	}
	if strings.Contains(readLog(t, log), " start --wait") {
		t.Fatal("unexpected compose start")
	}
}

func TestIdleRequiresStableInputs(t *testing.T) {
	testIdleRefusal(t, "manual start", func(model map[string]any) {
		model["secrets"] = map[string]any{"sample": map[string]string{"environment": "SF_INPUT"}}
		model["services"].(map[string]any)["web"].(map[string]any)["secrets"] = []string{"sample"}
	})
}

func TestIdleRequiresManualSetup(t *testing.T) {
	testIdleRefusal(t, "service_completed_successfully", func(model map[string]any) {
		model["services"].(map[string]any)["web"].(map[string]any)["depends_on"] = map[string]any{
			"db": map[string]any{"condition": "service_completed_successfully", "required": true},
		}
	})
}

func testIdleRefusal(t *testing.T, reason string, change func(map[string]any)) {
	_, _, project, flags, log := worktreeFixture(t)
	dir := filepath.Join(flags[1], project)
	config := filepath.Join(dir, "compose.json")
	manifest := filepath.Join(dir, "manifest.json")
	m, err := state.ReadManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var model map[string]any
	if err := json.Unmarshal(raw, &model); err != nil {
		t.Fatal(err)
	}
	change(model)
	if err := state.WritePrivate(config, model); err != nil {
		t.Fatal(err)
	}
	m.ConfigSHA256, err = state.SHA256File(config)
	if err != nil {
		t.Fatal(err)
	}
	m.WantRunning = true
	if err := state.WritePrivate(manifest, m); err != nil {
		t.Fatal(err)
	}

	t.Setenv("SF_INPUT", "synthetic-only")
	_, stderr, code := runCLI(t, append(flags, "--instance", project, "idle", "on")...)
	if code == 0 || !strings.Contains(stderr, "manual start") || !strings.Contains(stderr, reason) || strings.Contains(stderr, "SF_INPUT") || strings.Contains(stderr, "synthetic-only") {
		t.Fatalf("expected advice to start manually, got %d %q", code, stderr)
	}
	if p, err := state.ReadIdle(dir); err != nil || p.Minutes != 0 {
		t.Fatal("enrolled unsupported project", err)
	}

	// Simulate a previously enabled project, including a saved sleeper.
	if err := os.Truncate(log, 0); err != nil {
		t.Fatal(err)
	}
	for _, action := range []lifecycle.IdleAction{lifecycle.IdleSleep, lifecycle.IdleWake, lifecycle.IdleObserve} {
		p := state.Idle{Minutes: 1}
		if action != lifecycle.IdleSleep {
			p.Pending = action == lifecycle.IdleObserve
			p.Snapshot = m.ConfigSHA256
			p.Containers = []string{"original"}
		}
		if err := p.Save(dir); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-time.Hour)
		for _, file := range []string{manifest, filepath.Join(dir, "idle.json")} {
			if err := os.Chtimes(file, old, old); err != nil {
				t.Fatal(err)
			}
		}
		if err := lifecycle.IdleTransition(t.Context(), dir, action, old); err == nil || !strings.Contains(err.Error(), reason) {
			t.Fatalf("action=%v: %v", action, err)
		}
		if got, err := state.ReadIdle(dir); err != nil || !reflect.DeepEqual(p, got) {
			t.Fatal("changed idle intent", err)
		}
	}
	if readLog(t, log) != "" {
		t.Fatal("unexpected Docker operation")
	}
}
