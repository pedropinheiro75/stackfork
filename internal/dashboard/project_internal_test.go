package dashboard

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
)

func TestTailLinesCapsLinesAndBytes(t *testing.T) {
	if got := tailLines("a\nb\nc\n", 2); got != "b\nc" {
		t.Errorf("lines: %q", got)
	}
	long := strings.Repeat("x", 500)
	var b strings.Builder
	for i := 0; i < 100; i++ {
		b.WriteString(long + "\n")
	}
	got := tailLines(b.String(), 30)
	if len(got) > logTailBytes || !strings.HasSuffix(got, long) || strings.HasPrefix(got, "\n") {
		t.Errorf("len %d, must fit %d and end on the last line", len(got), logTailBytes)
	}
	one := tailLines(strings.Repeat("y", 3*logTailBytes), 30) // one huge line
	if len(one) != logTailBytes {
		t.Errorf("single line len %d", len(one))
	}
}

func TestProjectPartialOpen(t *testing.T) {
	s := resourcesServer(t)
	repo := s.repos.res.Repos[0]
	repo.Path = t.TempDir()
	repo.Worktrees[0].Path = repo.Path
	repo.Worktrees[1].Path = t.TempDir()
	const wake = "http://branch.localhost"
	const direct = "http://127.0.0.1:21001"
	for _, tc := range []struct {
		pending bool
		url     string
		want    string
		view    string
	}{
		{true, "", "", "unconfirmed"},
		{true, wake, wake, "unconfirmed"},
		{false, "", direct, "partial"},
	} {
		main := partialApp(tc.pending, tc.url)
		main.Project = "sf-a"
		peer := partialApp(false, "")
		peer.Project, peer.State = "sf-b", "running"
		peer.Apps[0].URL = "http://peer.localhost"
		s.cache.last.Instances[0], s.cache.last.Instances[1] = main, peer
		p := s.projectFor(repo, &config.Config{}, "")
		if p.Checkouts[0].State != "partial" || p.Checkouts[0].View.State != tc.view || p.Checkouts[0].OpenURL != tc.want || p.Entry.URL != tc.want || p.Checkouts[1].OpenURL != peer.Apps[0].URL {
			t.Errorf("pending %t wake %q: main %q entry %q peer %q", tc.pending, tc.url, p.Checkouts[0].OpenURL, p.Entry.URL, p.Checkouts[1].OpenURL)
		}
	}
}

// The page's state keeps its words. The richer one is in the view.
func TestProjectStateKeepsItsWords(t *testing.T) {
	s := resourcesServer(t)
	defer s.Close()
	repo := s.repos.res.Repos[0]
	for _, tc := range []struct {
		mutate      func(*inventory.Instance)
		state, view string
	}{
		{func(i *inventory.Instance) { i.State = inventory.StateRunning }, "running", "running"},
		{func(i *inventory.Instance) { i.State, i.Sleeping = inventory.StateStopped, true }, "stopped", "sleeping"},
		{func(i *inventory.Instance) { i.State = inventory.StateUnknown; i.Root = "/r/acme" }, "stopped", "unknown"},
		{func(i *inventory.Instance) { i.State = inventory.StateMissingBranch }, "stopped", "missing-branch"},
	} {
		in := inventory.Instance{Project: "sf-a", Branch: "main"}
		tc.mutate(&in)
		s.cache.last.Instances[0] = in
		c := s.projectFor(repo, &config.Config{}, "").Checkouts[0]
		if c.State != tc.state || c.View.State != tc.view {
			t.Errorf("state %q view %q, want %q and %q", c.State, c.View.State, tc.state, tc.view)
		}
	}
	repo.Worktrees = []repos.Worktree{{Path: "/r/acme", Branch: "main", Main: true}}
	if c := s.projectFor(repo, &config.Config{}, "").Checkouts[0]; c.State != "no-stack" || c.View != nil {
		t.Errorf("no instance: %+v", c)
	}
}

// A run that began after the inventory was read already decides the page: it
// offers the run, not a second start.
func TestProjectSeesARunThatBeganAfterTheInventory(t *testing.T) {
	s := silentDockerServer(t) // Docker answers here
	defer s.Close()
	repo := repos.Repo{Name: "down", Path: t.TempDir(), Worktrees: []repos.Worktree{{Path: "/w", Branch: "main", Main: true, Instance: &inventory.InstanceRef{Project: "sf-down"}}}}
	page := func() projectCheckout {
		t.Helper()
		return s.projectFor(repo, &config.Config{}, "").Checkouts[0]
	}
	if c := page(); c.State != "stopped" || c.View.Action(inventory.ActUp) == nil {
		t.Fatalf("before: %s %+v", c.State, c.View)
	}
	s.cache.mu.Lock()
	s.cache.lastAt = time.Now().Add(time.Hour) // the inventory stays as it is
	s.cache.mu.Unlock()
	run, err := runs.Begin(filepath.Join(s.NewStateBase, "sf-down"), runs.Meta{Command: "up", Trigger: "cli", Project: "sf-down", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if c := page(); c.State != "starting" || c.View.State != "starting" || c.View.Action(inventory.ActUp) != nil || c.View.Actions[0].Run != run.ID {
		t.Errorf("during: %s %+v", c.State, c.View)
	}
	if s.cache.last.Instances[0].LastRun != nil && s.cache.last.Instances[0].LastRun.Outcome == runs.Running {
		t.Error("the page changed the shared inventory")
	}
	run.Finish(nil)
	if c := page(); c.State != "stopped" || c.View.State != "stopped" {
		t.Errorf("after: %s %+v", c.State, c.View)
	}
}
