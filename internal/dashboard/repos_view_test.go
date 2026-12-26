package dashboard

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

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

// stateOf is what the rule says of an environment: one of the states of Docker, or sleeping.
func stateOf(s string) inventory.View {
	if s == "sleeping" {
		return decided(inventory.Instance{Root: "/x", State: inventory.StateStopped, Sleeping: true, WakeURL: "http://x.localhost"}).View
	}
	return decided(inventory.Instance{Root: "/x", State: s}).View
}

// A row starts or wakes a branch where nothing runs, or follows its run. For every other
// state the page of the branch has the actions.
func TestRowActionFollowsTheRule(t *testing.T) {
	for state, want := range map[string]string{
		"": "Start", "sleeping": "Wake", inventory.StateStopped: "Start",
		inventory.StateRunning: "", inventory.StatePartial: "", inventory.StateUnknown: "", inventory.StateMissingBranch: "",
	} {
		var ref *inventory.InstanceRef
		if state != "" {
			ref = &inventory.InstanceRef{View: stateOf(state)}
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
