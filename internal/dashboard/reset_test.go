package dashboard_test

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/runs"
)

type resetCall struct {
	checkout string
	current  bool
	fromMain bool
	fp       string
}

func branchOf(t *testing.T, checkout string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", checkout, "symbolic-ref", "--short", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// withReset installs a fake preview and a fake reset on the server and
// answers the native dialog with answer; it returns what each saw.
func (e *browserEnv) withReset(t *testing.T, blocked, answer bool, volumes ...string) (asked *string, calls *[]resetCall) {
	t.Helper()
	old := dashboard.Confirm
	t.Cleanup(func() { dashboard.Confirm = old })
	asked, calls = new(string), new([]resetCall)
	dashboard.Confirm = func(title, body string) (bool, error) { *asked = body; return answer, nil }
	var mu sync.Mutex
	e.srv.ResetPreview = func(_ context.Context, checkout string, fromMain, sync bool) (lifecycle.ResetPreview, error) {
		p := lifecycle.ResetPreview{Root: checkout, Branch: branchOf(t, checkout), Volumes: volumes, Blocked: blocked}
		p.Project, _, _ = lifecycle.CheckoutInstance(checkout, p.Branch, e.srv.NewStateBase, e.srv.LegacyStateBase)
		if !sync {
			return p, errors.New("the last question needs to know if the code can be updated")
		}
		if fromMain {
			p.FromMain, p.Recipe, p.Fingerprint = true, "-f compose.yaml", "fp-confirmed"
		}
		return p, nil
	}
	e.srv.ResetEnv = func(out, _ io.Writer, p lifecycle.ResetPreview, _ func(runs.Event)) error {
		mu.Lock()
		*calls = append(*calls, resetCall{p.Root, p.Blocked, p.FromMain, p.Fingerprint})
		mu.Unlock()
		io.WriteString(out, "rebuilding it\n")
		return nil
	}
	return
}

func TestResetAsksNamingTheVolumesThenStreams(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	e.get("/api/repos")
	asked, calls := e.withReset(t, false, true, "sf-x_db-data")
	rec := e.post("/api/actions", map[string]string{"action": "reset", "repo": repo, "path": repo}, reqOpts{})
	lines, final := ndjson(t, rec.Body.String())
	if rec.Code != 200 || final["ok"] != true || len(lines) != 1 || lines[0] != "rebuilding it" {
		t.Fatalf("%d lines=%v final=%v", rec.Code, lines, final)
	}
	if !strings.HasPrefix(rec.Body.String(), "{\"approved\":true}\n") {
		t.Errorf("the page does not learn that the person agreed: %s", rec.Body)
	}
	if !strings.Contains(*asked, "sf-x_db-data") {
		t.Fatalf("dialog: %q", *asked)
	}
	if len(*calls) != 1 || (*calls)[0] != (resetCall{repo, false, false, ""}) {
		t.Fatalf("%v", *calls)
	}
}

// The row of a branch that its checkout left asks for the environment of that branch. A
// reset takes the one of the branch that is there, so it does nothing.
func TestResetIsForTheEnvironmentOfTheRow(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	e.get("/api/repos")
	asked, calls := e.withReset(t, false, true, "sf-x_db-data")
	mine, _, err := lifecycle.CheckoutInstance(repo, "main", e.srv.NewStateBase, e.srv.LegacyStateBase)
	if err != nil {
		t.Fatal(err)
	}
	body := e.post("/api/actions", map[string]string{"action": "reset", "repo": repo, "path": repo, "project": "sf-other-0123456789ab"}, reqOpts{}).Body.String()
	if !strings.Contains(body, `"message":"the checkout is on main now. Switch it back`) || *asked != "" || len(*calls) != 0 {
		t.Errorf("%s asked %q, calls %v", body, *asked, *calls)
	}
	// the last scan has the branch that was there before
	gitIn(t, repo, "checkout", "-q", "-b", "later")
	body = e.post("/api/actions", map[string]string{"action": "reset", "repo": repo, "path": repo, "project": mine}, reqOpts{}).Body.String()
	if !strings.Contains(body, "the checkout is on later now.") || *asked != "" || len(*calls) != 0 {
		t.Errorf("%s asked %q, calls %v", body, *asked, *calls)
	}
	gitIn(t, repo, "checkout", "-q", "main")
	if body = e.post("/api/actions", map[string]string{"action": "reset", "repo": repo, "path": repo, "project": mine}, reqOpts{}).Body.String(); !strings.Contains(body, `"ok":true`) || len(*calls) != 1 {
		t.Errorf("%s calls %v", body, *calls)
	}
}

// One environment has one lock, also the one from before its project had the name of today.
// The look before the question has an end: the page waits for it, and nothing can stop it.
func TestResetLocksTheEnvironmentThatItDeletes(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	old, err := identity.LegacyProjectName(repo, "main")
	if err != nil {
		t.Fatal(err)
	}
	writeFixtureInstance(t, e.srv.LegacyStateBase, old, repo, "main", "web")
	e.get("/api/repos")
	e.withReset(t, false, true, "x_data")
	look, limited, locked := e.srv.ResetPreview, false, false
	e.srv.ResetPreview = func(ctx context.Context, checkout string, fromMain, sync bool) (lifecycle.ResetPreview, error) {
		_, limited = ctx.Deadline()
		return look(ctx, checkout, fromMain, sync)
	}
	dashboard.Confirm = func(string, string) (bool, error) { locked = e.srv.ActionLocked(old); return false, nil }
	e.post("/api/actions", map[string]string{"action": "reset", "repo": repo, "path": repo}, reqOpts{})
	if !locked || !limited {
		t.Errorf("locked %v, limited %v", locked, limited)
	}
}

func TestResetCancelledRunsNothing(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	e.get("/api/repos")
	_, calls := e.withReset(t, false, false)
	body := e.post("/api/actions", map[string]string{"action": "reset", "repo": repo, "path": repo}, reqOpts{}).Body.String()
	if want := `{"ok":false,"message":"cancelled; nothing was changed","cancelled":true}` + "\n"; body != want || len(*calls) != 0 {
		t.Fatalf("%s %v", body, *calls)
	}
}

// A blocked sync is part of the dialog text; accepting it continues with the current code.
// A plan with a host command that nobody trusted on this machine has a question of its
// own, after the one about the data. A no to it leaves everything as it is.
func TestResetAsksAboutUntrustedHostCommands(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	k := &knowledge.Knowledge{Schema: knowledge.CurrentSchema, Status: knowledge.StatusVerified, Plan: knowledge.Plan{Status: knowledge.PlanRecorded, Steps: []knowledge.Step{
		{ID: "up", Kind: knowledge.KindComposeUp}, {ID: "seed", Kind: knowledge.KindExec, On: knowledge.OnHost, Once: knowledge.OnceData, Cmd: "bun run db:seed"}}}}
	if err := verifiedFixture(k).Save(filepath.Join(repo, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	e.get("/api/repos")
	_, calls := e.withReset(t, false, true, "sf-x_db-data")
	reset := func(answers ...bool) (asked []string, body string) {
		dashboard.Confirm = func(_, text string) (bool, error) { asked = append(asked, text); return answers[len(asked)-1], nil }
		return asked, e.post("/api/actions", map[string]string{"action": "reset", "repo": repo, "path": repo}, reqOpts{}).Body.String()
	}
	asked, body := reset(true, false)
	if len(asked) != 2 || !strings.Contains(asked[0], "sf-x_db-data") || !strings.HasPrefix(asked[1], "Reset ready?\n\nIts plan runs host commands nobody approved on this machine.") || !strings.Contains(asked[1], "bun run db:seed") {
		t.Fatalf("%q", asked)
	}
	if _, final := ndjson(t, body); final["message"] != "cancelled; nothing ran" || final["cancelled"] != true || strings.Contains(body, "approved") || len(*calls) != 0 {
		t.Errorf("a no to the commands: %s, calls %v", body, *calls)
	}
	if asked, body = reset(true, true); len(asked) != 2 || !strings.Contains(body, `{"approved":true}`) || len(*calls) != 1 {
		t.Errorf("%q %s %v", asked, body, *calls)
	}
	if asked, _ = reset(true); len(asked) != 1 || len(*calls) != 2 {
		t.Errorf("now this machine trusts them: %q %v", asked, *calls)
	}
}

func TestResetBlockedSyncContinuesWithTheCurrentCode(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	e.get("/api/repos")
	_, calls := e.withReset(t, true, true)
	e.post("/api/actions", map[string]string{"action": "reset", "repo": repo, "path": repo}, reqOpts{})
	if len(*calls) != 1 || !(*calls)[0].current {
		t.Fatalf("%v", *calls)
	}
}

func TestResetIsGuardedLikeStart(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	e.get("/api/repos")
	_, calls := e.withReset(t, false, true)
	body := map[string]string{"action": "reset", "repo": repo, "path": repo}
	if rec := e.post("/api/actions", body, reqOpts{noToken: true}); rec.Code != 403 {
		t.Errorf("no token: %d", rec.Code)
	}
	if rec := e.post("/api/actions", body, reqOpts{origin: "http://evil.example"}); rec.Code != 403 {
		t.Errorf("bad origin: %d", rec.Code)
	}
	if rec := e.post("/api/actions", map[string]string{"action": "reset", "repo": repo, "path": filepath.Join(repo, "elsewhere")}, reqOpts{}); rec.Code != 403 {
		t.Errorf("a path the scan does not know: %d", rec.Code)
	}
	if rec := e.post("/api/actions", map[string]string{"action": "reset", "repo": repo, "branch": "main"}, reqOpts{}); rec.Code != 403 {
		t.Errorf("a branch is not a worktree: %d", rec.Code)
	}
	if len(*calls) != 0 {
		t.Fatalf("ran: %v", *calls)
	}
	e.srv.ResetEnv = nil
	if rec := e.post("/api/actions", body, reqOpts{}); rec.Code != 503 {
		t.Errorf("unavailable build: %d", rec.Code)
	}
}

// Reset environment is in the menu of the worktree in Repositories and in
// Environments, only where an environment exists.
func TestResetMenuItems(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	gitIn(t, repo, "worktree", "add", "-q", "-b", "wt", filepath.Join(repo, ".worktrees", "wt"))
	writeFixtureInstance(t, e.newDir, "sf-ready-1", repo, "main", "web")
	body := e.get("/fragments/repos").Body.String()
	if n := strings.Count(body, `data-ask="reset" data-project="sf-ready-1" data-repo-action="reset"`); n != 1 || strings.Count(body, `data-repo-action="reset"`) != 1 {
		t.Fatalf("want one Reset item (the worktree with an environment), got %d:\n%s", n, body)
	}
	if !strings.Contains(body, `data-path="`+repo+`"`) || !strings.Contains(body, "Reset environment&hellip;") {
		t.Error("the item must name its worktree and be labelled")
	}
	page := e.get("/").Body.String()
	if !strings.Contains(page, `data-repo-action="reset" data-repo="`+repo+`" data-path="`+repo+`"`) {
		t.Errorf("the menu in Environments lacks Reset:\n%s", page)
	}
}

// A worktree can live anywhere. The request that its row sends names the
// repository, the only thing that the server accepts.
func TestResetOfAWorktreeOutsideItsRepository(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	elsewhere, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(elsewhere, "login")
	gitIn(t, repo, "worktree", "add", "-q", "-b", "login", wt)
	writeFixtureInstance(t, e.newDir, "sf-ready-login-1", wt, "login", "web")
	e.get("/api/repos")
	_, calls := e.withReset(t, false, true)
	sent := regexp.MustCompile(`data-repo-action="reset" data-repo="([^"]*)" data-path="([^"]*)"`).FindStringSubmatch(e.get("/").Body.String())
	if sent == nil {
		t.Fatal("the row has no Reset")
	}
	rec := e.post("/api/actions", map[string]string{"action": "reset", "repo": sent[1], "path": sent[2]}, reqOpts{})
	if rec.Code != 200 || len(*calls) != 1 || (*calls)[0].checkout != wt {
		t.Fatalf("%q answers %d %s, calls %v", sent[1:], rec.Code, rec.Body.String(), *calls)
	}
}
