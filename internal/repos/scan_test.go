package repos

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
)

func writeKnowledge(t *testing.T, dir, status string, inputs ...knowledge.Input) {
	t.Helper()
	k := &knowledge.Knowledge{Status: status, Inputs: inputs}
	if status == knowledge.StatusVerified {
		k.Verification = &knowledge.Verification{RecipeHash: k.Plan.ExecutionHash(), RunID: 1, Mode: knowledge.ModeContainer}
	}
	if err := k.Save(filepath.Join(dir, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
}

func TestReadiness(t *testing.T) {
	root := tempRoot(t)
	mk := func(n string) string { return mkRepo(t, filepath.Join(root, n)) }

	verified := mk("verified")
	writeKnowledge(t, verified, knowledge.StatusVerified)

	stale := mk("stale")
	writeKnowledge(t, stale, knowledge.StatusVerified, knowledge.Input{Path: "f", SHA256: "0000"})

	draft := mk("draft")
	writeKnowledge(t, draft, knowledge.StatusDraft)

	adapter := mk("adapter")
	os.MkdirAll(filepath.Join(adapter, ".agent-dev"), 0o755)
	os.WriteFile(filepath.Join(adapter, ".agent-dev", "app.compose.yaml"), []byte("services: {}"), 0o644)

	prepared := mk("prepared")
	unknown := mk("mystery")

	profiles := t.TempDir()
	os.MkdirAll(filepath.Join(profiles, "p", "references"), 0o755)
	os.WriteFile(filepath.Join(profiles, "p", "references", "recipes.md"),
		[]byte("| Project | Startup |\n|---|---|\n| profiled-app | Nuxt + Postgres |\n"), 0o644)
	// a word in context.md or in a reference's prose is not a recipe row
	os.WriteFile(filepath.Join(profiles, "p", "context.md"), []byte("read the mentioned-app brief first\n"), 0o644)
	mentioned := mk("mentioned-app")
	profiled := mk("profiled-app")

	insts := []inventory.Instance{{Project: "sf-prepared-1", Root: prepared, Branch: "main", Files: []string{filepath.Join(prepared, "f")}}}
	cases := []struct {
		name, path, want, reasonHas string
	}{
		{"verified", verified, Ready, "verified knowledge"},
		{"stale", stale, Ready, "stale"},
		{"draft", draft, Draft, "draft"},
		{"adapter", adapter, NeedsLearn, "adapter"},
		{"prepared", prepared, NeedsLearn, "sf-prepared-1"},
		{"profiled-app", profiled, NeedsLearn, "profile"},
		{"mentioned-app", mentioned, Unknown, "never learned"},
		{"mystery", unknown, Unknown, "never learned"},
	}
	for _, c := range cases {
		got, reason := ReadinessOf(c.name, []string{c.path}, "main", insts, []string{filepath.Join(profiles, "p")})
		if got != c.want || !strings.Contains(reason, c.reasonHas) {
			t.Errorf("%s: got %s %q, want %s containing %q", c.name, got, reason, c.want, c.reasonHas)
		}
	}
}

func TestScanJoinsInstancesGroupsAndCounts(t *testing.T) {
	root := tempRoot(t)
	a := mkRepo(t, filepath.Join(root, "Acme", "alpha"))
	mkRepo(t, filepath.Join(root, "top"))
	git(t, a, "worktree", "add", "-q", "-b", "feat", filepath.Join(a, ".worktrees", "feat"))
	wt, _ := filepath.EvalSymlinks(filepath.Join(a, ".worktrees", "feat"))

	cfg := &config.Config{Roots: []string{root}}
	res := Scan(Options{Config: cfg, Instances: []inventory.Instance{
		{Project: "sf-feat-1", Root: wt, Branch: "feat", State: inventory.StateRunning},
	}})
	if !res.Configured || len(res.Roots) != 1 || res.Roots[0].Repos != 2 || len(res.Repos) != 2 {
		t.Fatalf("%+v", res)
	}
	var alpha, top *Repo
	for i := range res.Repos {
		switch res.Repos[i].Name {
		case "alpha":
			alpha = &res.Repos[i]
		case "top":
			top = &res.Repos[i]
		}
	}
	if alpha.Group != "Acme" || top.Group != "" || alpha.Running != 1 {
		t.Fatalf("alpha=%+v top=%+v", alpha, top)
	}
	if len(alpha.Worktrees) != 2 || alpha.Worktrees[1].Instance == nil || alpha.Worktrees[1].Instance.Project != "sf-feat-1" {
		t.Fatalf("worktrees %+v", alpha.Worktrees)
	}
}

// A root that is a repository itself is one of those that it holds.
func TestScanCountsARootThatIsARepository(t *testing.T) {
	root := mkRepo(t, filepath.Join(tempRoot(t), "work"))
	mkRepo(t, filepath.Join(root, "Acme", "app"))
	res := Scan(Options{Config: &config.Config{Roots: []string{root}}})
	if len(res.Roots) != 1 || res.Roots[0].Repos != 2 || len(res.Repos) != 2 {
		t.Fatalf("%+v", res)
	}
}

func TestScanWithNoRootsScansNothing(t *testing.T) {
	logPath := installGitLog(t)
	res := Scan(Options{Config: &config.Config{}})
	if res.Configured || len(res.Repos) != 0 || readLog(t, logPath) != "" {
		t.Fatalf("%+v", res)
	}
}

func TestSecondScanOfUnchangedRepoRunsNoGit(t *testing.T) {
	root := tempRoot(t)
	repo := mkRepo(t, filepath.Join(root, "proj"))
	cfg := &config.Config{Roots: []string{root}}
	cacheFile := filepath.Join(t.TempDir(), "repos-cache.json")
	logPath := installGitLog(t)

	first := Scan(Options{Config: cfg, CacheFile: cacheFile})
	if readLog(t, logPath) == "" || len(first.Repos) != 1 {
		t.Fatalf("first scan should have run git: %+v", first)
	}
	os.Truncate(logPath, 0)
	second := Scan(Options{Config: cfg, CacheFile: cacheFile})
	if got := readLog(t, logPath); got != "" {
		t.Fatalf("unchanged repo re-read:\n%s", got)
	}
	if len(second.Repos) != 1 || second.Repos[0].Worktrees[0].Branch != "main" {
		t.Fatalf("%+v", second)
	}

	// a change in the repo's refs is picked up
	git(t, repo, "branch", "newbranch")
	third := Scan(Options{Config: cfg, CacheFile: cacheFile})
	if got := readLog(t, logPath); got == "" || len(third.Repos[0].Branches) != 1 {
		t.Fatalf("changed repo not re-read: %q %+v", got, third.Repos[0].Branches)
	}

	// --rescan forces a re-read even when nothing changed
	os.Truncate(logPath, 0)
	Scan(Options{Config: cfg, CacheFile: cacheFile, Rescan: true})
	if readLog(t, logPath) == "" {
		t.Fatal("rescan must re-read")
	}
	if fi, err := os.Stat(cacheFile); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("cache file: %v %v", fi, err)
	}
}

// The real failure: a repo showed ready because a sibling worktree had an
// instance, though a new worktree could not be started from it.
func TestReadinessMeansAWorktreeIsStartable(t *testing.T) {
	main, sib, inst := siblingFixture(t)
	level, reason := ReadinessOf("proj", []string{main}, "main", []inventory.Instance{inst}, nil)
	if level != NeedsLearn || !strings.Contains(reason, "sf-proj-feat-a") {
		t.Fatalf("got %s %q", level, reason)
	}
	write(t, filepath.Join(sib, "only-here.yml"), "services: {}\n", 0o644)
	git(t, sib, "add", "only-here.yml")
	git(t, sib, "commit", "-q", "-m", "x")
	inst.Files = append(inst.Files, filepath.Join(sib, "only-here.yml"))
	level, reason = ReadinessOf("proj", []string{main}, "main", []inventory.Instance{inst}, nil)
	if level != Unknown || !strings.Contains(reason, "only-here.yml") || !strings.Contains(reason, "cannot seed") {
		t.Fatalf("got %s %q", level, reason)
	}
}

// A knowledge.json that fails to load is the reason, not "no verified knowledge".
func TestReadinessReportsUnloadableKnowledge(t *testing.T) {
	repo := t.TempDir()
	write(t, filepath.Join(repo, ".stackfork", "knowledge.json"), "{broken", 0o644)
	level, reason := ReadinessOf("proj", []string{repo}, "main", nil, nil)
	if level != NeedsLearn || !strings.Contains(reason, "cannot be loaded") || !strings.Contains(reason, "knowledge.json") {
		t.Fatalf("got %s %q", level, reason)
	}
}
