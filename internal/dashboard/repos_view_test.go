package dashboard

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

func repoWith(readiness string, states ...string) repos.Repo {
	r := repos.Repo{Name: "x", Readiness: readiness}
	for _, s := range states {
		i := decided(inventory.Instance{Root: "/x", State: s})
		if s == "sleeping" {
			i = decided(inventory.Instance{Root: "/x", State: inventory.StateStopped, Sleeping: true, WakeURL: "http://x.localhost"})
		}
		r.Worktrees = append(r.Worktrees, repos.Worktree{Instance: &inventory.InstanceRef{Project: "sf-x", State: i.State, View: i.View}})
		if s == inventory.StateRunning || s == inventory.StatePartial {
			r.Running++
		}
	}
	return r
}

func TestRepoStatusVocabulary(t *testing.T) {
	for _, c := range []struct {
		name         string
		repo         repos.Repo
		state, label string
	}{
		{"running", repoWith(repos.Ready, inventory.StateRunning), "ok", "1 running"},
		{"two running", repoWith(repos.Ready, inventory.StateRunning, inventory.StateRunning), "ok", "2 running"},
		{"partial", repoWith(repos.Ready, inventory.StatePartial), "attention", "1 partial"},
		{"stopped", repoWith(repos.Ready, inventory.StateStopped), "off", "Stopped"},
		{"sleeping", repoWith(repos.Ready, inventory.StateStopped, "sleeping"), "off", "1 sleeping"},
		{"not set up says so before it sleeps", repoWith(repos.NeedsLearn, "sleeping"), "off", "Not set up"},
		{"Docker is silent", repoWith(repos.Draft, inventory.StateUnknown), "attention", "1 unknown"},
		{"needs-learn", repoWith(repos.NeedsLearn), "off", "Not set up"},
		{"unknown", repoWith(repos.Unknown), "off", "Not set up"},
		{"draft", repoWith(repos.Draft), "attention", "Setup unverified"},
		{"ready, no instance", repoWith(repos.Ready), "ok", "Ready"},
	} {
		if got := repoChip(c.repo); got.Class != c.state || got.Label != c.label {
			t.Errorf("%s: got (%s, %s), want (%s, %s)", c.name, got.Class, got.Label, c.state, c.label)
		}
	}
}

func TestSortReposRunningThenRecent(t *testing.T) {
	now := time.Now()
	idleNew := repos.Repo{Name: "idle-new", LastCommit: now}
	runningOld := repos.Repo{Name: "running-old", Running: 1, LastCommit: now.Add(-48 * time.Hour)}
	b := repos.Repo{Name: "b", LastCommit: now.Add(-time.Hour)}
	a := repos.Repo{Name: "a", LastCommit: now.Add(-time.Hour)}
	in := []repos.Repo{idleNew, b, runningOld, a}
	got := sortRepos(in)
	want := []string{"running-old", "idle-new", "a", "b"}
	for i, n := range want {
		if got[i].Name != n {
			t.Fatalf("order %v, want %v", names(got), want)
		}
	}
	if in[0].Name != "idle-new" {
		t.Error("sortRepos must not reorder its input (the JSON order is the CLI's)")
	}
}

func names(rs []repos.Repo) (n []string) {
	for _, r := range rs {
		n = append(n, r.Name)
	}
	return
}

func TestAgo(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		t    time.Time
		want string
	}{
		{time.Time{}, "—"},
		{now.Add(-90 * time.Second), "1 min ago"},
		{now.Add(-2*time.Hour - time.Minute), "2 h ago"},
		{now.Add(-3*24*time.Hour - time.Minute), "3 d ago"},
		{now.Add(-21*24*time.Hour - time.Minute), "3 w ago"},
	} {
		if got := ago(c.t); got != c.want {
			t.Errorf("ago(%v) = %q, want %q", now.Sub(c.t), got, c.want)
		}
	}
}

func TestRelPath(t *testing.T) {
	home, _ := os.UserHomeDir()
	repo := filepath.Join(home, "code", "acme")
	for _, c := range []struct{ path, want string }{
		{repo, "main checkout"},
		{filepath.Join(repo, ".worktrees", "x"), ".worktrees/x"},
		{filepath.Join(home, "other", "wt"), "~/other/wt"},
		{"/srv/elsewhere", "/srv/elsewhere"},
	} {
		if got := relPath(repo, c.path); got != c.want {
			t.Errorf("relPath(%q) = %q, want %q", c.path, got, c.want)
		}
	}
}

func TestAheadBehindText(t *testing.T) {
	for _, c := range []struct {
		a, b     int
		upstream string
		want     string
	}{
		{3, 12, "origin/x", "3 ahead, 12 behind upstream"},
		{0, 0, "origin/x", "up to date"},
		{0, 0, "", "no upstream"},
		{2, 0, "origin/x", "2 ahead, 0 behind upstream"},
	} {
		if got := aheadBehindText(c.a, c.b, c.upstream); got != c.want {
			t.Errorf("aheadBehindText(%d,%d,%q) = %q, want %q", c.a, c.b, c.upstream, got, c.want)
		}
	}
}

func TestRepoChipTitleExplainsPartialInstances(t *testing.T) {
	c := repoChip(repoWith(repos.Ready, inventory.StateRunning, inventory.StatePartial, inventory.StateRunning))
	if c.Label != "2 running" || c.Title != "2 running, 1 partial" {
		t.Errorf("got %q / %q", c.Label, c.Title)
	}
	if c := repoChip(repoWith(repos.Ready, inventory.StateRunning)); c.Title != "" {
		t.Errorf("no partial, no title: %q", c.Title)
	}
}

// The Repositories row sends the request that Environments sends. Only a stopped
// checkout starts with its plan.
func TestRepoRowSendsTheRequestOfTheRule(t *testing.T) {
	s := resourcesServer(t)
	defer s.Close()
	s.cache.last.Docker.Reachable, s.repos.res.Configured = true, true
	row := func(mutate func(*inventory.Instance)) string {
		t.Helper()
		in := inventory.Instance{Project: "sf-a", Root: "/r/acme", Branch: "main", State: inventory.StateStopped}
		mutate(&in)
		in = decided(in)
		r := &s.repos.res.Repos[0]
		r.Readiness = repos.Ready
		r.Worktrees = []repos.Worktree{{Path: "/r/acme", Branch: "main", Main: true, Instance: &inventory.InstanceRef{Project: in.Project, State: in.State, View: in.View}}}
		req := httptest.NewRequest("GET", "/fragments/repos", nil)
		req.Host = "127.0.0.1:55512"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		_, actions, _ := strings.Cut(rec.Body.String(), `<span class="wt-actions">`)
		actions, _, _ = strings.Cut(actions, `<div class="menu-anchor">`)
		return strings.TrimSpace(actions)
	}
	for name, c := range map[string]struct {
		mutate func(*inventory.Instance)
		want   string
	}{
		"stopped":                          {func(*inventory.Instance) {}, `data-repo-action="start" data-repo="/r/acme" data-path="/r/acme">Start</button>`},
		"sleeping without an address":      {func(i *inventory.Instance) { i.Sleeping = true }, `data-action="up" data-project="sf-a">Start manually</button>`},
		"sleeping":                         {func(i *inventory.Instance) { i.Sleeping, i.WakeURL = true, "http://a.localhost" }, `href="http://a.localhost" target="_blank" rel="noopener" data-key="/r/acme/wt//r/acme/wake">Wake</a>`},
		"a run in progress":                {func(i *inventory.Instance) { i.LastRun = &inventory.LastRun{ID: 7, Outcome: "running"} }, `data-run-log data-project="sf-a" data-run-id="7" data-step="">View run</button>`},
		"partial, Environments has it all": {func(i *inventory.Instance) { i.State = inventory.StatePartial }, `>Show environment</a>`},
	} {
		if got := row(c.mutate); !strings.HasSuffix(got, c.want) || strings.Count(got, "class=\"btn") != 1 {
			t.Errorf("%s: got %s, want %s", name, got, c.want)
		}
	}
}

// A worktree's row starts or wakes a branch where nothing runs, or follows its
// run. For every other state Environments has the actions.
func TestRowActionFollowsTheRule(t *testing.T) {
	for state, want := range map[string]string{
		"": "Start", "sleeping": "Wake", inventory.StateStopped: "Start",
		inventory.StateRunning: "", inventory.StatePartial: "", inventory.StateUnknown: "", inventory.StateMissingBranch: "",
	} {
		var ref *inventory.InstanceRef
		if state != "" {
			ref = repoWith(repos.Ready, state).Worktrees[0].Instance
		}
		if got := rowAction(ref); got.Label != want {
			t.Errorf("%q: %+v, want %q", state, got, want)
		}
	}
	for _, state := range []string{inventory.StateStopped, inventory.StatePartial} {
		busy := decided(inventory.Instance{Root: "/x", State: state, LastRun: &inventory.LastRun{ID: 7, Outcome: "running"}})
		if got := rowAction(&inventory.InstanceRef{View: busy.View}); got.ID != "run" || got.Run != 7 {
			t.Errorf("a run in progress has no second start: %+v", got)
		}
	}
}
