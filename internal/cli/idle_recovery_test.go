package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/prune"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

func TestIdleRecovery(t *testing.T) {
	_, _, project, flags, _ := worktreeFixture(t)
	dir := filepath.Join(flags[1], project)
	state.SetWantRunning(dir, true)
	m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := lifecycle.IdlePort(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("DOCKER_HOST", "unix:///tmp/unused.sock")
	t.Setenv("DOCKER_CONTEXT", "")
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), `#!/bin/sh
case "$*" in
  ps*) exit 0 ;;
  inspect*) printf 'no|0|false\nno|0|false\n' ;;
  *" stop "*) echo stop >> "$EVENTS"; test "$RESULT" = success ;;
  *" start "*) echo start >> "$EVENTS" ;;
  *" ps "*) if [ -f "$EVENTS" ]; then printf '%s\n' "$AFTER"; else printf '%s\n' "$BEFORE"; fi ;;
  *) exit 2 ;;
esac
`)
	if err := os.MkdirAll(filepath.Join(flags[1], "proxy"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := state.WritePrivate(filepath.Join(flags[1], "proxy", "host.json"), struct{}{}); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	manifest := filepath.Join(dir, "manifest.json")
	if err := os.Chtimes(manifest, past, past); err != nil {
		t.Fatal(err)
	}
	web := fmt.Sprintf(`{"ID":"a","Service":"web","State":"running","Publishers":[{"URL":"127.0.0.1","TargetPort":8080,"PublishedPort":%d,"Protocol":"tcp"}]}`, port)
	up := web + "\n" + `{"ID":"b","Service":"db","State":"running"}`
	partial := strings.Replace(up, "running", "exited", 1)
	down := strings.ReplaceAll(up, "running", "exited")
	reserved := state.Idle{Minutes: 1, Containers: []string{"a", "b"}, Snapshot: m.ConfigSHA256, Services: map[string]string{"web": "a", "db": "b"}}
	pending := reserved
	pending.Pending = true
	fresh := state.Idle{Minutes: 1}
	for _, tc := range []struct {
		name                           string
		start                          state.Idle
		before, after, result, events  string
		wake, success, pending, asleep bool
	}{
		{"missing service", fresh, web, "", "", "", false, false, false, false},
		{"failed stop", fresh, up, up, "fail", "stop", false, false, false, false},
		{"partial stop", fresh, up, partial, "fail", "stop", false, false, true, false},
		{"unverified stop", fresh, up, "", "success", "stop", false, false, true, false},
		{"confirmed stop", fresh, up, down, "success", "stop", false, true, false, true},
		{"interrupted before stop", pending, up, "", "", "", false, false, false, false},
		{"interrupted after stop", pending, down, "", "", "", false, true, false, true},
		{"interrupted midway", pending, partial, "", "", "", false, false, true, false},
		{"replaced service", pending, strings.Replace(down, `"b"`, `"c"`, 1), "", "", "", false, false, true, false},
		{"missing after wake", reserved, down, web, "", "start", true, false, true, false},
		{"replaced after wake", reserved, down, strings.Replace(up, `"b"`, `"c"`, 1), "", "start", true, false, true, false},
		{"failed health after wake", pending, partial, strings.Replace(up, `"db"`, `"db","Health":"unhealthy"`, 1), "", "start", true, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := filepath.Join(t.TempDir(), "events")
			t.Setenv("EVENTS", events)
			t.Setenv("BEFORE", tc.before)
			t.Setenv("AFTER", tc.after)
			t.Setenv("RESULT", tc.result)
			if err := tc.start.Save(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(filepath.Join(dir, "idle.json"), past, past); err != nil {
				t.Fatal(err)
			}
			err := lifecycle.IdleTransition(t.Context(), dir, tc.wake, past)
			log, _ := os.ReadFile(events)
			if (err == nil) != tc.success || strings.TrimSpace(string(log)) != tc.events {
				t.Fatalf("commands %q, transition error %v", log, err)
			}
			p, err := state.ReadIdle(dir)
			if err != nil || p.Sleeping() != tc.asleep || p.Pending != tc.pending || p.Reserved() != (tc.pending || tc.asleep) {
				t.Fatalf("idle %+v, %v", p, err)
			}
			if inventory.AllSleeping(inventory.Options{NewStateBase: flags[1], LegacyStateBase: flags[3]}) != tc.asleep {
				t.Fatal("incorrect Docker deferral")
			}
		})
	}
}

func TestIdlePendingPrune(t *testing.T) {
	_, _, project, flags, _ := worktreeFixture(t)
	dir := filepath.Join(flags[1], project)
	state.SetWantRunning(dir, true)
	for _, legacy := range []bool{false, true} {
		if legacy {
			if err := os.WriteFile(filepath.Join(dir, "idle.json"), []byte(`{"minutes":1,"containers":["a"]}`), 0600); err != nil {
				t.Fatal(err)
			}
		} else if err := (state.Idle{Minutes: 1, Containers: []string{"a"}, Pending: true}).Save(dir); err != nil {
			t.Fatal(err)
		}
		opts := inventory.Options{NewStateBase: flags[1], LegacyStateBase: flags[3]}
		inv, err := inventory.Collect(opts)
		if err != nil || len(inv.Instances) != 1 || inv.Instances[0].Sleeping || !inv.Instances[0].IdlePending || inv.Docker.Deferred {
			t.Fatalf("legacy %t: missing pending state, %v", legacy, err)
		}
		now := time.Now()
		plan := prune.BuildPlan(inv, flags[1], flags[3], prune.Listings{}, now)
		if len(plan.Candidates) != 1 || len(prune.Select(plan.Candidates, prune.Scopes{Stopped: true}, 0, now)) != 0 {
			t.Fatal("pending branch selected by stopped scope")
		}
		var b strings.Builder
		if _, err := cmdList(&b, nil, flags[1], flags[3]); err != nil || !strings.Contains(b.String(), "idle pending") {
			t.Fatal("missing recovery state", b.String(), err)
		}
	}
}
