package dashboard_test

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
)

func ofRepo(repo string) string {
	return "name=" + url.QueryEscape(filepath.Base(repo)) + "&path=" + url.QueryEscape(repo)
}

// page is a tab of the page of a repository, as the server writes it.
func (e *browserEnv) page(repo, tab string) string {
	return e.get("/fragments/repository?" + ofRepo(repo) + "&tab=" + tab).Body.String()
}

// steps are what Startup draws of a repository, in the mode that it uses.
func (e *browserEnv) steps(repo string) map[string]lifecycle.GraphNode {
	e.t.Helper()
	var p struct {
		Mode     string `json:"default_mode"`
		Workflow map[string]lifecycle.Graph
	}
	if err := json.Unmarshal(e.get("/api/project?"+ofRepo(repo)).Body.Bytes(), &p); err != nil {
		e.t.Fatal(err)
	}
	out := map[string]lifecycle.GraphNode{}
	for _, n := range p.Workflow[p.Mode].Nodes {
		if n.Kind == "step" {
			out[n.ID] = n
		}
	}
	return out
}

// Nobody recorded how it starts. The page shows what a start would run, and where each
// step comes from.
func TestRepositoryShowsTheDerivedSteps(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("svc")
	os.WriteFile(filepath.Join(repo, "package.json"), []byte(`{"scripts":{"db:migrate":"m","db:seed\"><img src=x onerror=alert(1)>":"s"}}`), 0o644)
	steps := e.steps(repo)
	for id, source := range map[string]string{"prepare": "adapter .agent-dev/app.compose.yaml", "up": "implicit: starts every service"} {
		if n := steps[id]; n.PlanState != "derived" || n.Source != source {
			t.Errorf("%s: %+v", id, n)
		}
	}
	found := false
	for _, n := range steps {
		found = found || strings.HasPrefix(n.Command, "npm run db:migrate") && strings.HasPrefix(n.Source, "auto-detected: ")
	}
	if !found {
		t.Errorf("the detected migration: %+v", steps)
	}
	has(t, "configuration", e.page(repo, "configuration"), []string{"<span>Container</span>", " steps, read from the files. Nobody recorded them<"}, []string{"data-mode-for", "plan --trust", "<img src=x", "data-notice"})

	setMode(t, repo, "hybrid") // the steps that nobody recorded are for containers
	has(t, "another mode", e.page(repo, "configuration"), []string{"<span>Container</span>"}, []string{"data-mode-for"})
}

// Ready (verified knowledge) but with no recipe anywhere: a start would refuse.
func TestRepositorySaysThatAStartWouldBeRefused(t *testing.T) {
	e := newBrowserEnv(t)
	repo := scratchRepoAt(t, filepath.Join(e.root, "norecipe"))
	if err := verifiedFixture(&knowledge.Knowledge{Status: knowledge.StatusVerified}).Save(filepath.Join(repo, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Load()
	if err := errors.Join(cfg.Map(repo, "NPM_TOKEN", "keychain:npm"), cfg.Save()); err != nil { // it would not come to the secrets either
		t.Fatal(err)
	}
	has(t, "a refusal", e.page(repo, "configuration"), []string{`data-notice="refusal"`, "no recorded prepare recipe", "0 steps, "}, nil)
}

// A repository that is not set up only says how to set it up, and nothing is derived for it.
func TestRepositoryThatNeedsLearnIsNotDerived(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.needsLearnRepo("svc")
	for _, tab := range []string{"startup", "configuration"} {
		has(t, tab, e.page(repo, tab), []string{`data-notice="setup"`}, []string{`data-notice="refusal"`, "rp-mode-h"})
	}
	e.steps(repo)
	if n := e.derived(repo); n != 0 {
		t.Errorf("derived %d times for a repository that is not set up", n)
	}
}

func TestDerivedStepsAreCachedUntilAnEvent(t *testing.T) {
	e := newBrowserEnv(t)
	e.srv.RescanAfter = time.Hour // only an event may drop the cache, never the clock
	repo := e.readyRepo("svc")
	for _, tab := range []string{"branches", "startup", "configuration"} {
		e.page(repo, tab)
	}
	e.steps(repo)
	if n := e.derived(repo); n != 1 {
		t.Fatalf("derived %d times for one page", n)
	}
	rec := e.post("/api/actions", map[string]string{"action": "start", "repo": repo, "path": repo}, reqOpts{})
	if rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	e.srv.Wait()
	e.page(repo, "branches")
	if n := e.derived(repo); n != 2 {
		t.Fatalf("derived %d times after a Start, want 2", n)
	}
	setMode(t, repo, "container")
	if rec := e.post("/api/config", map[string]string{"op": "set-hostname", "value": "{app}-{worktree}"}, reqOpts{}); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	e.srv.Wait()
	e.page(repo, "branches")
	if n := e.derived(repo); n != 3 {
		t.Fatalf("derived %d times after a change of the settings, want 3", n)
	}
	// the list of repositories says nothing about steps: it derives none
	e.rescan()
	e.list()
	if n := e.derived(repo); n != 3 {
		t.Errorf("the list derived them: %d", n)
	}
}

func TestRepositoryWithoutTheHookHasNoSteps(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("svc")
	e.srv.DerivePlan = nil
	has(t, "no hook", e.page(repo, "configuration"), []string{`<span class="bp-note">verified</span>`}, []string{"rp-mode-h", " steps, ", "data-notice"})
	e.srv.DerivePlan = func(string, []inventory.Instance) (lifecycle.DerivedPlan, error) {
		return lifecycle.DerivedPlan{}, errors.New("no <files>")
	}
	has(t, "files that it cannot read", e.page(repo, "configuration"), []string{`data-notice="plan"`, "no &lt;files&gt;"}, []string{"rp-mode-h", " steps, "})
}

// Knowledge verified in a linked worktree serves the whole repository: the page says where
// the steps come from, never that nobody recorded them.
func TestRepositoryShowsKnowledgeVerifiedInAWorktree(t *testing.T) {
	e := newBrowserEnv(t)
	repo := scratchRepoAt(t, filepath.Join(e.root, "svc"))
	os.MkdirAll(filepath.Join(repo, ".agent-dev"), 0o755)
	os.WriteFile(filepath.Join(repo, ".agent-dev", "app.compose.yaml"), []byte(fixtureCompose), 0o644)
	wt := filepath.Join(repo, ".worktrees", "chore-218")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "-b", "chore-218", wt).CombinedOutput(); err != nil {
		t.Fatalf("%s", out)
	}
	k := &knowledge.Knowledge{Status: knowledge.StatusVerified,
		Verification: &knowledge.Verification{Date: "2026-05-01", Confirmation: "works"},
		Plan:         knowledge.Plan{Status: knowledge.PlanRecorded, Steps: []knowledge.Step{{ID: "up", Kind: knowledge.KindComposeUp}}}}
	if err := verifiedFixture(k).Save(filepath.Join(wt, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	has(t, "borrowed", e.page(repo, "configuration"), []string{"1 step, from worktree chore-218 (verified)"}, nil)
	if n := e.steps(repo)["up"]; n.PlanState == "" || n.PlanState == "derived" {
		t.Errorf("a recorded step: %+v", n)
	}
}
