package dashboard

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// emptyServer knows no environment and no repository.
func emptyServer(t *testing.T) *Server {
	t.Helper()
	s, err := New(t.TempDir(), t.TempDir(), "test", 55513)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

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
	if body := page(); !strings.Contains(body, `<div id="docker-banner" class="notice notice-failed" role="alert" hidden>`) || !strings.Contains(body, `<b>1 of 2 running</b>`) {
		t.Error("the banner shows while Docker answers, or the count is wrong")
	}
	t.Setenv("FAKE_PS_EXIT", "1")
	s.cache.lastAt = time.Time{}
	body := page()
	for _, want := range []string{`<div id="docker-banner" class="notice notice-failed" role="alert">`, `data-docker-retry`, "</svg>Unknown</span>", `<b>0 of 2 running</b>`, `Not answering`} {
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

// What was read before an action ended is old. The next reader looks again, also when
// such a read is still on its way.
func TestTheListIsReadAgainAfterAnAction(t *testing.T) {
	for _, waits := range []bool{false, true} {
		bin := t.TempDir()
		began, goOn := filepath.Join(bin, "began"), filepath.Join(bin, "go")
		testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\n: > '"+began+"'\nwhile [ ! -e '"+goOn+"' ]; do sleep 0.02; done\n")
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		c := &inventoryCache{}
		read := func(name string) chan string {
			got := make(chan string, 1)
			go func() {
				inv, _ := c.get(inventory.Options{NewStateBase: t.TempDir(), LegacyStateBase: t.TempDir(), Version: name})
				got <- inv.Version
			}()
			return got
		}
		before := read("before")
		for i := 0; i < 500; i++ {
			if _, err := os.Stat(began); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		c.stale() // the action ends
		var after chan string
		if waits {
			after = read("after")
			time.Sleep(100 * time.Millisecond)
		}
		if err := os.WriteFile(goOn, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := <-before; got != "before" {
			t.Errorf("the first one has what it asked for: %q", got)
		}
		if !waits {
			after = read("after")
		}
		if got := <-after; got != "after" {
			t.Errorf("waits %v: a reader after the action got %q", waits, got)
		}
		if got := <-read("shared"); got != "after" {
			t.Errorf("waits %v: then it is shared again: %q", waits, got)
		}
	}
}

// After the yes to a reset the branch says so, before there is a run to show.
func TestTheStateOfABranchThatIsReset(t *testing.T) {
	s := silentDockerServer(t)
	_, root, _, _, err := s.resolveInstance("sf-up")
	if err != nil {
		t.Fatal(err)
	}
	var asks, during string
	old := Confirm
	t.Cleanup(func() { Confirm = old })
	Confirm = func(string, string) (bool, error) { asks = lines(t, s, time.Now()); return true, nil }
	s.ResetPreview = func(context.Context, string, bool, bool) (lifecycle.ResetPreview, error) {
		return lifecycle.ResetPreview{Project: "sf-up"}, nil
	}
	s.ResetEnv = func(io.Writer, io.Writer, lifecycle.ResetPreview, func(runs.Event)) error {
		during = lines(t, s, time.Now())
		return nil
	}
	s.streamReset(httptest.NewRecorder(), &repos.Repo{Name: "acme", Path: root}, root, "sf-up", false)
	const before = "sf-down: stopped, sf-up: running live"
	if after := lines(t, s, time.Now()); asks != before || during != "sf-down: stopped, sf-up: resetting live" || after != before {
		t.Errorf("asks: %s\nduring: %s\nafter: %s", asks, during, after)
	}
}

// Only an action of the page, and a run that moves, say that the inventory is old.
func TestWhatMakesTheListOld(t *testing.T) {
	s := silentDockerServer(t)
	old := func(do func()) bool {
		s.cache.lastAt = time.Now()
		do()
		return s.cache.lastAt.IsZero()
	}
	step := func(obs func(runs.Event)) error {
		s.cache.lastAt = time.Now()
		obs(runs.Event{Project: "sf-up", Run: 1, Step: "up", State: runs.StepRunning})
		return nil
	}
	s.StartEnv = func(_, _ io.Writer, r StartRequest) error { return step(r.Observer) }
	s.ResetEnv = func(_, _ io.Writer, _ lifecycle.ResetPreview, obs func(runs.Event)) error { return step(obs) }
	s.ResetPreview = func(context.Context, string, bool, bool) (lifecycle.ResetPreview, error) {
		return lifecycle.ResetPreview{Project: "sf-up"}, nil
	}
	confirm := Confirm
	t.Cleanup(func() { Confirm = confirm })
	Confirm = func(string, string) (bool, error) { return true, nil }
	repo := &repos.Repo{Name: "acme", Path: t.TempDir()}
	send := func(method, path, token string) func() {
		return func() {
			req := httptest.NewRequest(method, path, strings.NewReader("{}"))
			req.Host = "127.0.0.1:55513"
			req.Header.Set("X-Stackfork-Token", token)
			req.Header.Set("Origin", "http://"+req.Host)
			s.Handler().ServeHTTP(httptest.NewRecorder(), req)
		}
	}
	for what, c := range map[string]struct {
		do   func()
		want bool
	}{
		"a read":                 {send("GET", "/api/instances", s.Token), false},
		"a page without a token": {send("POST", "/api/actions", ""), false},
		"an action":              {send("POST", "/api/actions", s.Token), true},
		"a step of a start":      {func() { s.streamStart(httptest.NewRecorder(), repo, repo.Path, "", actionRequest{}, new(string)) }, true},
		"a step of a reset":      {func() { s.streamReset(httptest.NewRecorder(), repo, repo.Path, "sf-up", false) }, true},
	} {
		if got := old(c.do); got != c.want {
			t.Errorf("%s: %v", what, got)
		}
	}
}

// Repositories and the page of a project show the last scan, some seconds old. What the
// dashboard does to a branch since then is on them too.
func TestTheScanHasWhatTheDashboardDoes(t *testing.T) {
	s := silentDockerServer(t)
	ref := func(project, state string) *inventory.InstanceRef {
		return &inventory.InstanceRef{Project: project, State: "running", Lane: 2, View: inventory.View{State: state, Label: "Before", Live: true}}
	}
	s.repos.at = time.Now()
	s.repos.res = &repos.Result{Repos: []repos.Repo{{Path: "/a", Worktrees: []repos.Worktree{{Path: "/a"}, {Path: "/a/1", Instance: ref("sf-a", "running")}, {Path: "/a/2", Instance: ref("sf-b", "running")}, {Path: "/a/3", Instance: ref("sf-c", inventory.ViewStarting)}}}}}
	read := func() string {
		res, _ := s.currentRepos()
		var out []string
		for _, w := range res.Repos[0].Worktrees[1:] {
			out = append(out, fmt.Sprint(w.Instance.Project, " ", w.Instance.View.Label, " ", w.Instance.Lane))
		}
		return strings.Join(out, ", ")
	}
	const before = "sf-a Before 2, sf-b Before 2, sf-c Before 2"
	if got := read(); got != before {
		t.Errorf("%s", got)
	}
	s.doing.Store("sf-a", "Removing…")
	s.doing.Store("sf-c", "Resetting…")
	if got := read(); got != "sf-a Removing… 2, sf-b Before 2, sf-c Before 2" {
		t.Errorf("the run of sf-c says more: %s", got)
	}
	s.doing.Clear()
	if got := read(); got != before {
		t.Errorf("the scan itself changed: %s", got)
	}
}
