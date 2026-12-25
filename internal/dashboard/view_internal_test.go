package dashboard

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// silentDockerServer has a branch that runs and one that does not. FAKE_PS is
// what Docker answers, and FAKE_PS_EXIT=1 makes it silent.
func silentDockerServer(t *testing.T) *Server {
	t.Helper()
	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), `#!/bin/sh
if [ "$1" = ps ]; then printf '%s' "$FAKE_PS"; exit "${FAKE_PS_EXIT:-0}"; fi
printf false
`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	base := t.TempDir()
	for _, project := range []string{"sf-up", "sf-down"} {
		root := t.TempDir()
		if out, err := exec.Command("git", "init", "-q", "-b", "main", root).CombinedOutput(); err != nil {
			t.Fatalf("git init: %v: %s", err, out)
		}
		dir := filepath.Join(base, project)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		m := state.Manifest{Project: project, Root: root, Branch: "main", Hostname: project + ".localhost", WantRunning: true}
		if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
			t.Fatal(err)
		}
		if err := state.WritePrivate(filepath.Join(dir, "compose.json"), map[string]any{"services": map[string]any{"db": map[string]any{}}}); err != nil {
			t.Fatal(err)
		}
	}
	row, _ := json.Marshal(map[string]string{"State": "running", "Status": "Up 5 minutes",
		"Labels": "com.docker.compose.project=sf-up,com.docker.compose.service=db,io.stackfork.root=/x"})
	t.Setenv("FAKE_PS", string(row))
	s, err := New(base, t.TempDir(), "test", 55513)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// lines is "project: view" at now of every branch, read again from Docker.
func lines(t *testing.T, s *Server, now time.Time) string {
	t.Helper()
	s.cache.mu.Lock()
	s.cache.lastAt = time.Time{} // the 2 s are over
	s.cache.mu.Unlock()
	inv, err := s.cache.get(s.inventoryOptions())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, i := range s.decide(inv, now) {
		live := ""
		if i.View.Live {
			live = " live"
		}
		out = append(out, i.Project+": "+i.View.Line()+live)
	}
	slices.Sort(out)
	return strings.Join(out, ", ")
}

// A silent Docker does not turn a running branch into a stopped one. The page
// says when it last saw it, however many times it asks.
func TestSilentDockerShowsTheLastSighting(t *testing.T) {
	s := silentDockerServer(t)
	defer s.Close()
	now := time.Date(2026, 12, 25, 15, 0, 0, 0, time.Local) // the test's only clock
	t.Setenv("FAKE_PS_EXIT", "1")
	if got := lines(t, s, now); got != "sf-down: unknown (Docker does not answer) live, sf-up: unknown (Docker does not answer) live" {
		t.Errorf("nothing was seen yet: %s", got)
	}
	t.Setenv("FAKE_PS_EXIT", "0")
	if got := lines(t, s, now); got != "sf-down: stopped, sf-up: running live" {
		t.Errorf("Docker answers: %s", got)
	}
	s.cache.mu.Lock()
	for p, v := range s.cache.seen { // the answer came half an hour ago
		v.at = now.Add(-30 * time.Minute)
		s.cache.seen[p] = v
	}
	s.cache.mu.Unlock()
	// A checkout that is away for one answer says nothing about its services.
	up, err := state.ReadManifest(filepath.Join(s.NewStateBase, "sf-up", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(up.Root, up.Root+"-away"); err != nil {
		t.Fatal(err)
	}
	if got := lines(t, s, now); !strings.HasSuffix(got, "sf-up: checkout missing (its folder is gone)") {
		t.Errorf("the checkout is away: %s", got)
	}
	if err := os.Rename(up.Root+"-away", up.Root); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_PS_EXIT", "1")
	for day, want := range map[time.Time]string{now: "sf-up: unknown (running at 14:30) live", now.Add(24 * time.Hour): "sf-up: unknown (running on Dec 25 at 14:30) live"} {
		for range 2 {
			if got := lines(t, s, day); !strings.HasSuffix(got, want) {
				t.Errorf("Docker went silent: %s, want %s", got, want)
			}
		}
	}
	for _, i := range s.cache.last.Instances {
		if i.View.Reason != "Docker does not answer" {
			t.Errorf("a request changed the shared inventory: %+v", i.View)
		}
	}
	t.Setenv("FAKE_PS_EXIT", "0")
	if got := lines(t, s, now); got != "sf-down: stopped, sf-up: running live" {
		t.Errorf("Docker is back: %s", got)
	}
}

// The first HTML already says that Docker is silent, and counts what runs for sure.
func TestIndexSaysThatDockerIsSilent(t *testing.T) {
	old := IndexWait
	IndexWait = time.Minute
	defer func() { IndexWait = old }()
	s := silentDockerServer(t)
	defer s.Close()
	page := func() string {
		req := httptest.NewRequest("GET", "/", nil)
		req.Host = "127.0.0.1:55513"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec.Body.String()
	}
	if body := page(); !strings.Contains(body, `<div id="docker-banner" class="banner banner-failed" role="alert" hidden>`) || !strings.Contains(body, `id="rail-count-instances">1/2<`) {
		t.Error("the banner shows while Docker answers, or the count is wrong")
	}
	t.Setenv("FAKE_PS_EXIT", "1")
	s.cache.lastAt = time.Time{}
	body := page()
	for _, want := range []string{`<div id="docker-banner" class="banner banner-failed" role="alert">`, `id="docker-retry"`, "?</span>Unknown</span>", `id="rail-count-instances">0/2<`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %s", want)
		}
	}
}

// A failed wake puts Start manually first, and a failed sleep only says so.
func TestIdleFailureReachesTheView(t *testing.T) {
	s := resourcesServer(t)
	defer s.Close()
	in := &s.cache.last.Instances[0]
	in.State, in.Sleeping, in.WantRunning, in.IdleMinutes, in.WakeURL = inventory.StateStopped, true, true, 30, "http://x.localhost"
	s.cache.last.Docker.Reachable = true
	for _, c := range []struct {
		action         lifecycle.IdleAction
		problem, first string
	}{{lifecycle.IdleWake, "Wake failed", "up"}, {lifecycle.IdleSleep, "Sleep failed", "wake"}, {lifecycle.IdleObserve, "", "wake"}} {
		s.idleFailures.Store(in.Project, idleFailure{at: time.Now(), action: c.action})
		inv, err := s.collect()
		if err != nil {
			t.Fatal(err)
		}
		if v := inv.Instances[0].View; v.State != "sleeping" || v.Problem != c.problem || v.Actions[0].ID != c.first {
			t.Errorf("%s: %+v", c.action, v)
		}
	}
}
