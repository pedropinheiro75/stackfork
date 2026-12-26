package cli

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
)

func gitAt(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// A caller that means one branch gets that one or nothing. A checkout can be on another
// one by now, or belong to another repository, and an empty folder in a repository is a
// part of its main checkout.
func TestStartEnvRefusesAnotherBranch(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	wt, empty := filepath.Join(repo, ".worktrees", "one"), filepath.Join(repo, ".worktrees", "gone")
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "init"}, {"worktree", "add", "-q", "-b", "two", wt}} {
		gitAt(t, repo, args...)
	}
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		checkout, branch, repo string
		refused                bool
	}{
		{wt, "one", "", true}, {wt, "two", "", false}, {empty, "main", "", true}, {repo, "main", "", false}, {empty, "", "", false}, {wt, "", "", false},
		{wt, "two", repo, false}, {repo, "main", repo, false}, {repo, "main", link, false}, {wt, "two", t.TempDir(), true}, {repo, "main", wt, true},
	} {
		err := StartEnv(io.Discard, io.Discard, StartOptions{Checkout: c.checkout, Branch: c.branch, Repo: c.repo, NewStateBase: t.TempDir(), LegacyStateBase: t.TempDir()})
		if refused := err != nil && strings.Contains(err.Error(), "checked out any more. Nothing was started"); refused != c.refused || err == nil {
			t.Errorf("%s on %q of %q: %v", filepath.Base(c.checkout), c.branch, c.repo, err)
		}
	}
}

// The upstream and the secrets can take their time. A checkout that is another one after
// them starts nothing, and a reset deletes nothing.
func TestStartEnvLooksAtTheCheckoutAgain(t *testing.T) {
	repo, state, base, log := resetFixture(t)
	start := func(reset bool, meanwhile func(root string)) error {
		sync := syncRepo
		defer func() { syncRepo = sync }()
		syncRepo = func(root string, timeout time.Duration, ff bool) repos.SyncResult {
			meanwhile(root)
			return repos.SyncResult{}
		}
		return StartEnv(io.Discard, io.Discard, StartOptions{Checkout: repo, NewStateBase: state, LegacyStateBase: base[3], Reset: reset, Current: true})
	}
	before := dockerLog(log)
	for _, c := range []struct {
		reset bool
		left  string
	}{{false, "started"}, {true, "deleted"}} {
		err := start(c.reset, func(root string) { gitAt(t, root, "switch", "-q", "-C", "other") })
		if err == nil || !strings.HasSuffix(err.Error(), " does not have main checked out any more. Nothing was "+c.left) {
			t.Errorf("another branch, reset %v: %v", c.reset, err)
		}
		gitAt(t, repo, "switch", "-q", "main")
		// the same branch of another repository: the folder is a worktree of that one now
		away := repo + "-away"
		err = start(c.reset, func(root string) {
			other := t.TempDir()
			gitAt(t, other, "init", "-q", "-b", "trunk")
			gitAt(t, other, "commit", "-q", "--allow-empty", "-m", "init")
			if err := os.Rename(root, away); err != nil {
				t.Fatal(err)
			}
			gitAt(t, other, "worktree", "add", "-q", "-b", "main", root)
		})
		if err == nil || !strings.HasSuffix(err.Error(), " does not have main checked out any more. Nothing was "+c.left) {
			t.Errorf("another repository, reset %v: %v", c.reset, err)
		}
		if err := os.RemoveAll(repo); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(away, repo); err != nil {
			t.Fatal(err)
		}
	}
	if l := strings.TrimPrefix(dockerLog(log), before); destructive(log) != countLines(before, " down ")+countLines(before, " up -d ") {
		t.Errorf("Docker heard of it:\n%s", l)
	}
	if r, err := runs.Get(onlyRunDir(t, state), 2); err != nil || r.Outcome != runs.Failed || strings.Contains(stepStates(r), "up=succeeded") {
		t.Errorf("the run: %+v %v", r, err)
	}
	if err := start(false, func(string) {}); err != nil {
		t.Errorf("nothing changed: %v", err)
	}
}
