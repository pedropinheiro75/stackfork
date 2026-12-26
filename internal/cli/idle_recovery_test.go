package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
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
  "ps --all "*) echo "$*" >> "$EVENTS"; printf '%s\n' "$PROJECT_IDS"; test "$RESULT" != lookup-error ;;
  ps*) exit 0 ;;
  inspect*) printf 'no|0|false\nno|0|false\n' ;;
  *" stop "*) echo stop >> "$EVENTS"; test "$RESULT" = success ;;
  *" start "*) echo start >> "$EVENTS"; test "$RESULT" != reject ;;
  *" ps "*) if [ -f "$EVENTS" ]; then printf '%s\n' "$AFTER"; else printf '%s\n' "$BEFORE"; fi
            test "$RESULT" != compose-error ;;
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
	stopping := pending
	stopping.PendingTarget = "exited"
	fresh := state.Idle{Minutes: 1}
	for _, tc := range []struct {
		name                          string
		start                         state.Idle
		before, after, result, events string
		action                        lifecycle.IdleAction
		success, pending, asleep      bool
	}{
		{"missing service", fresh, web, "", "", "", lifecycle.IdleSleep, false, false, false},
		{"failed stop", fresh, up, up, "fail", "stop", lifecycle.IdleSleep, false, true, false},
		{"reported stop still running", fresh, up, up, "success", "stop", lifecycle.IdleSleep, false, true, false},
		{"failed stop already exited", fresh, up, down, "fail", "stop", lifecycle.IdleSleep, false, false, true},
		{"partial stop", fresh, up, partial, "fail", "stop", lifecycle.IdleSleep, false, true, false},
		{"unverified stop", fresh, up, "", "success", "stop", lifecycle.IdleSleep, false, true, false},
		{"confirmed stop", fresh, up, down, "success", "stop", lifecycle.IdleSleep, true, false, true},
		{"no longer pending", fresh, up, down, "success", "", lifecycle.IdleObserve, true, false, false},
		{"already confirmed", reserved, up, "", "", "", lifecycle.IdleObserve, true, false, true},
		{"pending before fresh stop", pending, up, down, "success", "", lifecycle.IdleSleep, false, true, false},
		{"changed mapping", pending, strings.Replace(up, "8080", "8081", 1), "", "", "", lifecycle.IdleObserve, false, true, false},
		{"unhealthy pair", pending, strings.Replace(up, `"db"`, `"db","Health":"unhealthy"`, 1), "", "", "", lifecycle.IdleObserve, false, true, false},
		{"interrupted before stop", pending, up, "", "", "", lifecycle.IdleObserve, true, false, false},
		{"interrupted after stop", pending, down, "", "", "", lifecycle.IdleObserve, true, false, true},
		{"interrupted midway", pending, partial, "", "", "", lifecycle.IdleObserve, false, true, false},
		{"replaced service", pending, strings.Replace(down, `"b"`, `"c"`, 1), "", "", "", lifecycle.IdleObserve, false, true, false},
		{"missing after wake", reserved, down, web, "", "start", lifecycle.IdleWake, false, true, false},
		{"replaced after wake", reserved, down, strings.Replace(up, `"b"`, `"c"`, 1), "", "start", lifecycle.IdleWake, false, true, false},
		{"old partial stop", stopping, partial, partial, "reject", "start", lifecycle.IdleWake, false, true, false},
		{"failed health after wake", pending, partial, strings.Replace(up, `"db"`, `"db","Health":"unhealthy"`, 1), "", "start", lifecycle.IdleWake, false, true, false},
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
			err := lifecycle.IdleTransition(t.Context(), dir, tc.action, past)
			log, _ := os.ReadFile(events)
			if (err == nil) != tc.success || strings.TrimSpace(string(log)) != tc.events {
				t.Fatalf("commands %q, transition error %v", log, err)
			}
			p, err := state.ReadIdle(dir)
			if err != nil || p.Sleeping() != tc.asleep || p.Pending != tc.pending || p.Reserved() != (tc.pending || tc.asleep) {
				t.Fatalf("idle %+v, %v", p, err)
			}
			if p.Pending && tc.events == "stop" && p.PendingTarget != "exited" {
				t.Fatal("missing stop target")
			}
			if p.Pending && tc.events == "start" && p.PendingTarget != "running" {
				t.Fatal("missing wake target")
			}
			if inventory.AllSleeping(inventory.Options{NewStateBase: flags[1], LegacyStateBase: flags[3]}) != tc.asleep {
				t.Fatal("incorrect Docker deferral")
			}
		})
	}
	t.Run("changed before wake", func(t *testing.T) {
		lookup := "ps --all --filter label=com.docker.compose.project=" + project + " --quiet"
		for _, tc := range []struct {
			name                      string
			start                     state.Idle
			rows, ids, result, events string
			manual                    bool
		}{
			{"missing service", reserved, strings.Split(down, "\n")[1], "", "", "", true},
			{"replacement", reserved, strings.Replace(down, `"b"`, `"c"`, 1), "", "", "", true},
			{"empty lines", reserved, "", "", "", lookup, true},
			{"empty array", reserved, "[]", "", "", lookup, true},
			{"exited container", reserved, "", "a", "", lookup, false},
			{"different container", reserved, "[]", "other", "", lookup, false},
			{"lookup failed", reserved, "", "", "lookup-error", lookup, false},
			{"compose failed", reserved, "", "", "compose-error", "", false},
			{"invalid JSON", reserved, "{", "", "", "", false},
			{"skipped row", reserved, "[null]", "", "", "", false},
			{"pending stop", stopping, "", "", "", "", false},
			{"unconfirmed", pending, "[]", "", "", "", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				events := filepath.Join(t.TempDir(), "events")
				t.Setenv("EVENTS", events)
				t.Setenv("BEFORE", tc.rows)
				t.Setenv("PROJECT_IDS", tc.ids)
				t.Setenv("RESULT", tc.result)
				if err := tc.start.Save(dir); err != nil {
					t.Fatal(err)
				}
				record := filepath.Join(dir, "idle.json")
				before, err := os.ReadFile(record)
				if err != nil {
					t.Fatal(err)
				}
				err = lifecycle.IdleTransition(t.Context(), dir, lifecycle.IdleWake, past)
				if err == nil || (err == lifecycle.ErrIdleChanged) != tc.manual {
					t.Errorf("unexpected wake result: %v", err)
				}
				log, err := os.ReadFile(events)
				if err != nil && !os.IsNotExist(err) || strings.TrimSpace(string(log)) != tc.events {
					t.Errorf("unexpected commands %q: %v", log, err)
				}
				if after, err := os.ReadFile(record); err != nil || string(before) != string(after) {
					t.Fatal("changed reservation", err)
				}
			})
		}
	})
	t.Run("failed stop settles", func(t *testing.T) {
		events := filepath.Join(t.TempDir(), "events")
		t.Setenv("EVENTS", events)
		t.Setenv("RESULT", "fail")
		t.Setenv("BEFORE", up)
		t.Setenv("AFTER", up)
		record := filepath.Join(dir, "idle.json")
		if err := fresh.Save(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(record, past, past); err != nil {
			t.Fatal(err)
		}
		transition := func(action lifecycle.IdleAction) error {
			return lifecycle.IdleTransition(t.Context(), dir, action, past)
		}
		if err := transition(lifecycle.IdleSleep); err == nil {
			t.Fatal("missing stop error")
		}
		if err := transition(lifecycle.IdleWake); err != lifecycle.ErrIdleStopping {
			t.Fatalf("visit during unconfirmed stop got %v", err)
		}
		if err := transition(lifecycle.IdleObserve); err != nil {
			t.Fatal(err)
		}
		if p, err := state.ReadIdle(dir); err != nil || !p.Pending || p.PendingTarget != "exited" {
			t.Fatal("lost stop reservation", p, err)
		}
		// The stop never took effect. A later observation can now confirm
		// the original pair is still running without a second command.
		if err := os.Chtimes(record, past, past); err != nil {
			t.Fatal(err)
		}
		if err := transition(lifecycle.IdleObserve); err != nil {
			t.Fatal(err)
		}
		if p, err := state.ReadIdle(dir); err != nil || p.Reserved() || p.Minutes != fresh.Minutes {
			t.Fatal("stop did not settle", p, err)
		}
		if log, err := os.ReadFile(events); err != nil || strings.TrimSpace(string(log)) != "stop" {
			t.Fatalf("commands %q, %v", log, err)
		}
	})
	t.Run("visit during stop", func(t *testing.T) {
		events := filepath.Join(t.TempDir(), "events")
		t.Setenv("EVENTS", events)
		t.Setenv("RESULT", "reject")
		t.Setenv("BEFORE", up)
		t.Setenv("AFTER", up)
		if err := stopping.Save(dir); err != nil {
			t.Fatal(err)
		}
		err := lifecycle.IdleTransition(t.Context(), dir, lifecycle.IdleWake, past)
		if _, statErr := os.Stat(events); !os.IsNotExist(statErr) || err != lifecycle.ErrIdleStopping {
			t.Fatalf("premature start during stop, got %v", err)
		}
		for _, rows := range []string{up, down} {
			t.Setenv("BEFORE", rows)
			if err := lifecycle.IdleTransition(t.Context(), dir, lifecycle.IdleObserve, past); err != nil {
				t.Fatal(err)
			}
			got, err := state.ReadIdle(dir)
			if err != nil || !got.Reserved() || got.Sleeping() != (rows == down) || (rows == up && got.PendingTarget != "exited") {
				t.Fatal(got, err)
			}
		}
	})
	for _, tc := range []struct {
		name, target, rows, events string
	}{
		{"visit during partial stop", "exited", partial, ""},
		{"visit during unknown operation", "", up, ""},
		{"visit during partial wake", "running", partial, "start"},
		{"visit after exit", "exited", down, "start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := filepath.Join(t.TempDir(), "events")
			t.Setenv("EVENTS", events)
			t.Setenv("RESULT", "reject") // Record admission without opening a port.
			t.Setenv("BEFORE", tc.rows)
			p := pending
			p.PendingTarget = tc.target
			if err := p.Save(dir); err != nil {
				t.Fatal(err)
			}
			err := lifecycle.IdleTransition(t.Context(), dir, lifecycle.IdleWake, past)
			log, _ := os.ReadFile(events)
			if err == nil || (err == lifecycle.ErrIdleStopping) != (tc.events == "") || strings.TrimSpace(string(log)) != tc.events {
				t.Fatalf("commands %q, transition error %v", log, err)
			}
		})
	}
	// The watcher can die while Compose is still changing the stack.
	// A fresh record cannot settle on the previous state.
	for _, tc := range []struct {
		name, target, rows string
		pending, asleep    bool
	}{
		{"stop still running", "exited", up, true, false},
		{"start still pending", "running", down, true, false},
		{"stop finished", "exited", down, false, true},
		{"legacy running", "", up, true, false},
		{"legacy exited", "", down, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := filepath.Join(t.TempDir(), "events")
			t.Setenv("EVENTS", events)
			t.Setenv("BEFORE", tc.rows)
			p := pending
			p.PendingTarget = tc.target
			if err := p.Save(dir); err != nil {
				t.Fatal(err)
			}
			if err := lifecycle.IdleTransition(t.Context(), dir, lifecycle.IdleObserve, past); err != nil {
				t.Fatal(err)
			}
			got, err := state.ReadIdle(dir)
			if err != nil || got.Pending != tc.pending || got.Sleeping() != tc.asleep || (!got.Pending && got.PendingTarget != "") {
				t.Fatal(got, err)
			}
			if _, err := os.Stat(events); !os.IsNotExist(err) {
				t.Fatal("observation changed Docker state")
			}
		})
	}
	publishedPort := func(t *testing.T) (net.Listener, string) {
		t.Helper()
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		host := ln.Addr().(*net.TCPAddr).Port
		probe := *m
		probe.Ports = slices.Clone(m.Ports)
		for i, p := range probe.Ports {
			if p.Host == port {
				probe.Ports[i].Host = host
			}
		}
		if err := state.WritePrivate(manifest, &probe); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := state.WritePrivate(manifest, m); err != nil {
				t.Error(err)
			}
		})
		rows := strings.Replace(up, fmt.Sprintf("\"PublishedPort\":%d", port), fmt.Sprintf("\"PublishedPort\":%d", host), 1)
		return ln, rows
	}
	t.Run("pending wake", func(t *testing.T) {
		p := pending
		p.PendingTarget = "running"
		for _, tc := range []struct {
			name   string
			action lifecycle.IdleAction
			ready  bool
		}{
			{"observer", lifecycle.IdleObserve, true},
			{"visit", lifecycle.IdleWake, true},
			{"changed mapping", lifecycle.IdleWake, false},
			{"closed port", lifecycle.IdleObserve, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ln, rows := publishedPort(t)
				events := filepath.Join(t.TempDir(), "events")
				t.Setenv("EVENTS", events)
				t.Setenv("RESULT", "reject")
				switch tc.name {
				case "closed port":
					ln.Close()
				case "changed mapping":
					rows = strings.Replace(rows, "8080", "8081", 1)
				}
				t.Setenv("BEFORE", rows)
				if err := p.Save(dir); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				err := lifecycle.IdleTransition(ctx, dir, tc.action, past)
				if (err == nil) != tc.ready || ctx.Err() != nil {
					t.Errorf("ready = %t, unexpected recovery result: %v", tc.ready, err)
				}
				got, err := state.ReadIdle(dir)
				if err != nil || got.Reserved() == tc.ready || got.Pending == tc.ready || !tc.ready && got.PendingTarget != "running" {
					t.Errorf("unexpected wake reservation: %+v, %v", got, err)
				}
				if _, err := os.Stat(events); !os.IsNotExist(err) {
					t.Fatal("started an already running service")
				}
			})
		}
	})
	t.Run("published before listening", func(t *testing.T) {
		ln, rows := publishedPort(t)
		events := filepath.Join(t.TempDir(), "events")
		t.Setenv("EVENTS", events)
		t.Setenv("RESULT", "success")
		t.Setenv("BEFORE", strings.ReplaceAll(rows, "running", "exited"))
		t.Setenv("AFTER", rows)
		if err := reserved.Save(dir); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		stop := context.AfterFunc(ctx, func() { ln.Close() })
		defer stop()
		done := make(chan struct{})
		var wakeErr error
		go func() {
			defer close(done)
			wakeErr = lifecycle.IdleTransition(ctx, dir, lifecycle.IdleWake, past)
		}()
		defer func() {
			cancel()
			<-done
			if wakeErr != nil {
				t.Error(wakeErr)
			}
		}()
		// Docker can accept the connection and then close it before
		// the app binds. The second connection stays open for HTTP.
		first, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		if p, err := state.ReadIdle(dir); err != nil || !p.Pending || p.PendingTarget != "running" {
			t.Error("lost pending wake", p, err)
		}
		first.Close()
		second, err := ln.Accept()
		if err != nil {
			t.Fatal("wake did not retry the closed port", err)
		}
		defer second.Close()
		if err := second.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if n, err := second.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			t.Fatalf("expected a silent probe followed by close, got %d bytes, %v", n, err)
		}
		<-done
		if p, err := state.ReadIdle(dir); err != nil || p.Reserved() {
			t.Fatal("wake did not settle", p, err)
		}
		if log, err := os.ReadFile(events); err != nil || string(log) != "start\n" {
			t.Fatalf("expected one start, got %q, %v", log, err)
		}
	})
	t.Run("long stop", func(t *testing.T) {
		// Both containers can still be running when the ordinary 75s
		// window expires. A visit must not overwrite the pending stop.
		config := filepath.Join(dir, "compose.json")
		raw, err := os.ReadFile(config)
		if err != nil {
			t.Fatal(err)
		}
		var model map[string]any
		if err := json.Unmarshal(raw, &model); err != nil {
			t.Fatal(err)
		}
		model["services"].(map[string]any)["web"].(map[string]any)["stop_grace_period"] = "1m35s"
		if err := state.WritePrivate(config, model); err != nil {
			t.Fatal(err)
		}
		m.ConfigSHA256, err = state.SHA256File(config)
		if err != nil {
			t.Fatal(err)
		}
		if err := state.WritePrivate(manifest, m); err != nil {
			t.Fatal(err)
		}
		p := stopping
		p.Services = nil // Older records saved only the container IDs.
		p.Snapshot = m.ConfigSHA256
		if err := p.Save(dir); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "idle.json")
		then := time.Now().Add(-82 * time.Second)
		if err := os.Chtimes(path, then, then); err != nil {
			t.Fatal(err)
		}
		events := filepath.Join(t.TempDir(), "events")
		t.Setenv("EVENTS", events)
		t.Setenv("RESULT", "reject")
		t.Setenv("BEFORE", up)
		for _, action := range []lifecycle.IdleAction{lifecycle.IdleObserve, lifecycle.IdleWake} {
			err := lifecycle.IdleTransition(t.Context(), dir, action, past)
			if action == lifecycle.IdleObserve && err != nil || action == lifecycle.IdleWake && err != lifecycle.ErrIdleStopping {
				t.Fatalf("long stop %s: %v", action, err)
			}
			got, err := state.ReadIdle(dir)
			if err != nil || !got.Pending || got.PendingTarget != "exited" {
				t.Fatal("lost long stop", got, err)
			}
		}
		t.Setenv("BEFORE", down)
		if err := lifecycle.IdleTransition(t.Context(), dir, lifecycle.IdleObserve, past); err != nil {
			t.Fatal(err)
		}
		if got, err := state.ReadIdle(dir); err != nil || !got.Sleeping() {
			t.Fatal("missed exit", got, err)
		}
		if _, err := os.Stat(events); !os.IsNotExist(err) {
			t.Fatal("changed Docker during long stop")
		}
	})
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
		if _, err := cmdList(&b, nil, flags[1], flags[3]); err != nil || !strings.Contains(b.String(), "changing state (sleep or wake in progress)") {
			t.Fatal("missing recovery state", b.String(), err)
		}
	}
}

// Killing the watcher releases its locks before the Compose stop has to
// finish. Even a successful up can still be followed by the old stop.
func TestManualStartDuringIdleStop(t *testing.T) {
	main, _, project, flags, log := worktreeFixture(t)
	dir := filepath.Join(flags[1], project)
	m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(dir, "idle.json")
	args := append(append([]string{}, flags...), "--root", main, "--instance", project)
	up := `{"ID":"a","Service":"web","State":"running"}` + "\n" + `{"ID":"b","Service":"db","State":"running"}`
	down := strings.ReplaceAll(up, "running", "exited")
	for _, tc := range []struct {
		name, command, target, rows string
		age                         time.Duration
		legacy, allow               bool
	}{
		{"both running", "up", "exited", up, 0, false, false},
		{"partial", "start web", "exited", strings.Replace(up, "running", "exited", 1), 0, false, false},
		{"still running", "restart db", "exited", up, 0, false, false},
		{"unknown target", "up", "", up, 0, false, false},
		{"missing status", "up", "exited", "", 0, false, false},
		{"different pair", "up", "exited", strings.Replace(down, `"b"`, `"c"`, 1), 0, false, false},
		{"already exited", "up", "exited", down, 0, false, true},
		{"old stop", "start web", "exited", up, 2 * time.Minute, false, true},
		{"legacy stop", "up", "", up, 2 * time.Minute, true, false},
		{"legacy exit", "up", "", down, 0, true, true},
		{"legacy timeout", "up", "", up, 16 * time.Minute, true, true},
		{"interrupted wake", "restart db", "running", up, 0, false, true},
		{"manual stop", "stop web", "exited", up, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := state.Idle{Minutes: 1, Pending: true, PendingTarget: tc.target, Containers: []string{"a", "b"}, Services: map[string]string{"web": "a", "db": "b"}, Snapshot: m.ConfigSHA256}
			if tc.legacy {
				p.Services = nil
			}
			if err := p.Save(dir); err != nil {
				t.Fatal(err)
			}
			if tc.age > 0 {
				past := time.Now().Add(-tc.age)
				if err := os.Chtimes(record, past, past); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.Stat(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Truncate(log, 0); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DOCKER_FAKE_STATUS", tc.rows)
			_, stderr, code := runCLI(t, append(args, strings.Fields(tc.command)...)...)
			called := strings.Contains(readLog(t, log), " "+tc.command+" ")
			got, err := state.ReadIdle(dir)
			if err != nil {
				t.Fatal(err)
			}
			if tc.allow {
				if code != 0 || !called || got.Reserved() {
					t.Fatalf("manual recovery failed: %d %v %+v %s", code, called, got, stderr)
				}
				return
			}
			after, err := os.Stat(record)
			if err != nil {
				t.Fatal(err)
			}
			if code == 0 || called || !strings.Contains(stderr, "stopping") || !got.Pending || got.PendingTarget != tc.target || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
				t.Fatalf("lost stop protection: %d %v %+v %s", code, called, got, stderr)
			}
		})
	}
}
