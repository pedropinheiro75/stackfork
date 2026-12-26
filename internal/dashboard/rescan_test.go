package dashboard_test

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// After an action the page has what it did, and not what the last scan saw. No scan comes by
// itself here.
func TestAnActionIsInTheNextAnswer(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("acme")
	gitIn(t, repo, "branch", "fix/one")
	e.rescan()
	e.srv.RescanAfter = time.Hour
	old := dashboard.Confirm
	t.Cleanup(func() { dashboard.Confirm = old })
	dashboard.Confirm = func(string, string) (bool, error) { return true, nil }
	tree := filepath.Join(repo, ".worktrees", "fix-one")
	does := func(path string, body map[string]string, there bool) {
		t.Helper()
		if rec := e.post(path, body, reqOpts{}); !strings.Contains(rec.Body.String(), `"ok":true`) {
			t.Fatal(rec.Body)
		}
		var res repos.Result
		if err := json.Unmarshal(e.get("/api/repos").Body.Bytes(), &res); err != nil || len(res.Repos) != 1 {
			t.Fatalf("%v %+v", err, res)
		}
		if n := len(res.Repos[0].Worktrees); n > 1 != there || there && res.Repos[0].Worktrees[1].Path != tree {
			t.Errorf("after %v: %+v", body, res.Repos[0].Worktrees)
		}
	}
	does("/api/actions", map[string]string{"action": "worktree-add", "repo": repo, "branch": "fix/one"}, true)
	does("/api/run", map[string]string{"command": "git -C '" + repo + "' worktree remove '" + tree + "'"}, false)
}
