package dashboard

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// repositoryOf is a page of a repository that is set up, with what a test changes on it.
func repositoryOf(tab string, set func(*repositoryPage)) repositoryPage {
	p := repositoryPage{Repo: repos.Repo{Name: "acme web", Path: "/src/acme web", DefaultBranch: "main", Readiness: repos.Ready},
		Tab: tab, Ready: true, Chip: chipView{Class: "off", Glyph: glyphOff, Label: "Ready"}}
	if set != nil {
		set(&p)
	}
	return p
}

var keyOf = regexp.MustCompile(` data-key="([^"]*)"`)

// repositoryHTML is a page without its icons and with R for its path. A key names one
// control: a poll gives the focus and an open menu back by it.
func repositoryHTML(t *testing.T, p repositoryPage) string {
	t.Helper()
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "repository-parts", p); err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, m := range keyOf.FindAllStringSubmatch(b.String(), -1) {
		if keys[m[1]] {
			t.Errorf("two controls have the key %s", m[1])
		}
		keys[m[1]] = true
	}
	return strings.ReplaceAll(icons.ReplaceAllString(b.String(), ""), p.Path, "R")
}

// The branches come in one order: the main checkout, the worktrees as in Environments, the
// ones that never started, and what is not checked out with the newest commit first.
func TestRepositoryRows(t *testing.T) {
	now := time.Now()
	ago := func(days int) time.Time { return now.Add(-time.Duration(days) * 24 * time.Hour) }
	repo := repos.Repo{Name: "acme-web", Path: "/src/acme-web"}
	tree := func(dir, branch string, set func(*repos.Worktree)) {
		w := repos.Worktree{Path: "/src/acme-web/.worktrees/" + dir, Branch: branch, LastCommit: ago(1), Upstream: "origin/" + branch}
		if set != nil {
			set(&w)
		}
		repo.Worktrees = append(repo.Worktrees, w)
	}
	tree("nap", "spike/nap", nil)
	tree("new", "a/new", func(w *repos.Worktree) { w.Upstream, w.Dirty = "", true })
	tree("sha", "detached-07c0f1ab99", func(w *repos.Worktree) { w.Upstream = "" })
	tree("two", "fix/two", func(w *repos.Worktree) { w.Ahead, w.Behind = 2, 3 })
	tree("old", "fix/old", func(w *repos.Worktree) { w.Ahead = 2 })
	tree("", "main", func(w *repos.Worktree) { w.Path, w.Main, w.Behind = "/src/acme-web", true, 3 })
	repo.Branches = []repos.Branch{{Name: "docs/readme", LastCommit: ago(6), Upstream: "origin/docs/readme"}, {Name: "chore/deps", LastCommit: ago(3)}, {Name: "just/now", LastCommit: ago(2), Ahead: 1, Upstream: "o/x"}, {Name: "lost/tree", LastCommit: ago(9)}}
	env := func(project, branch, state, root string, lane int, set func(*inventory.Instance)) inventory.Instance {
		i := inst("acme-web", project, branch, state, root == repo.Path, now)
		i.Lane, i.Root = lane, root
		return with(i, func(i *inventory.Instance) {
			if set != nil {
				set(i)
			}
		})
	}
	at := func(dir string) string { return "/src/acme-web/.worktrees/" + dir }
	envs := []inventory.Instance{
		env("sf-main", "main", "running", repo.Path, 0, nil), env("sf-old", "fix/old", "stopped", at("old"), 3, nil), env("sf-two", "fix/two", "partial", at("two"), 1, nil),
		env("sf-nap", "spike/nap", "stopped", at("nap"), 2, func(i *inventory.Instance) { i.Sleeping, i.WakeURL = true, "http://nap.localhost" }),
		env("sf-before", "before/new", "running", at("new"), 4, nil), // what the checkout of a/new had before
		env("sf-now", "just/now", "running", at("just-now"), 4, nil), // a start made its worktree after the scan
		env("sf-lost", "lost/tree", inventory.StateMissingCheckout, at("lost-tree"), 1, nil),
	}
	s := emptyServer(t)
	for _, m := range []state.Manifest{{Project: "sf-two", Root: at("two"), Branch: "fix/two"}, {Project: "sf-old", Root: at("old"), Branch: "fix/old"}} {
		dir := filepath.Join(s.NewStateBase, m.Project)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
			t.Fatal(err)
		}
		ends := []error{nil, nil}
		if m.Project == "sf-old" {
			ends = []error{errors.New("no space")}
		}
		for _, end := range ends {
			run, err := runs.Begin(dir, runs.Meta{Command: "start-env", Project: m.Project})
			if err != nil {
				t.Fatal(err)
			}
			run.Finish(end)
		}
	}
	live := liveView{Repo: repo.Path, Targets: map[string]worktreeLive{at("two"): {Behind: "Behind, not updated"}}, Cleanup: &cleanupView{Candidates: []cleanupCandidate{{Path: at("old"), Title: "PR #4 merged"}}}}

	var got []string
	for _, r := range s.repoRows(repo, envs, inventory.DockerStatus{Reachable: true}, live) {
		line := fmt.Sprintf("%s (%s) [%s %d] %s: %s%s, %s, %s", r.Name, r.Ref, r.Node(), r.Lane(), r.Place, r.Chip().Label, strings.TrimRight(" "+r.Problem(), " "), r.Sync, cmp.Or(r.Button().Label, "Start asks"))
		for word, on := range map[string]bool{", changes": r.Dirty, ", last": r.Last, ", the trunk": r.Main, ", note": r.Live != nil, ", cleanup": r.Cleanup != nil} {
			if on {
				line += word
			}
		}
		if r.Run != nil {
			line += fmt.Sprintf(", run %d", r.Run.ID)
		}
		got = append(got, line)
	}
	want := `main (main) [on 0] main checkout: Running, 3 behind, Show, the trunk
fix/two (fix/two) [on 1] .worktrees/two: Partial, 2 ahead, 3 behind, Show, note, run 2
just/now (just/now) [on 4] .worktrees/just-now: Running, 1 ahead, Show
spike/nap (spike/nap) [sleep 2] .worktrees/nap: Sleeping, up to date, Wake
fix/old (fix/old) [off 3] .worktrees/old: Stopped Start failed, 2 ahead, Start, cleanup, run 1
a/new (a/new) [none 0] .worktrees/new: No environment, no upstream, Start asks, changes
detached @ 07c0f1a (detached-07c0f1ab99) [none 0] .worktrees/sha: No environment, no upstream, Start asks
chore/deps (chore/deps) [none 0] no worktree: No environment, no upstream, Start asks
docs/readme (docs/readme) [none 0] no worktree: No environment, up to date, Start asks
lost/tree (lost/tree) [none 0] no worktree: No environment, no upstream, Start asks, last`
	if g := strings.Join(got, "\n"); g != want {
		t.Errorf("\n%s\nwant\n%s", g, want)
	}
	if rows := s.repoRows(repos.Repo{Path: "/x"}, nil, inventory.DockerStatus{}, liveView{}); len(rows) != 0 {
		t.Errorf("%+v", rows)
	}
}

// A run that began after the inventory was read already decides the row: it offers the run,
// not a second start.
func TestRepositoryRowSeesARunThatJustBegan(t *testing.T) {
	s := emptyServer(t)
	dir := filepath.Join(s.NewStateBase, "sf-x")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), state.Manifest{Project: "sf-x", Root: "/r", Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	in := decided(inventory.Instance{Project: "sf-x", Root: "/r", Branch: "main", State: inventory.StateStopped})
	repo := repos.Repo{Path: "/r", Worktrees: []repos.Worktree{{Path: "/r", Branch: "main", Main: true}}}
	row := func() repoRow {
		t.Helper()
		return s.repoRows(repo, []inventory.Instance{in}, inventory.DockerStatus{Reachable: true}, liveView{})[0]
	}
	if r := row(); r.Env.View.State != inventory.StateStopped || r.Button().ID != inventory.ActUp || r.Run != nil {
		t.Fatalf("before: %+v", r.Env.View)
	}
	run, err := runs.Begin(dir, runs.Meta{Command: "up", Trigger: "cli", Project: "sf-x", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	if r := row(); r.Env.View.State != inventory.ViewStarting || r.Button().ID != inventory.ActRun || r.Button().Run != run.ID || r.Run.ID != run.ID {
		t.Errorf("while it runs: %+v", r.Env.View)
	}
	if in.LastRun != nil {
		t.Error("the page changed the shared inventory")
	}
	run.Finish(nil)
	if r := row(); r.Env.View.State != inventory.StateStopped || r.Run.Outcome != runs.Succeeded {
		t.Errorf("after: %+v", r.Env.View)
	}
}

// A repository says the same on its page and in the list: what runs or needs a look, else
// how far its set up is, else what rests.
func TestRepoState(t *testing.T) {
	for _, c := range []struct {
		readiness, states  string
		class, label, more string
	}{
		{repos.Ready, "", "off", "Ready", ""},
		{repos.Ready, "running", "ok", "Running", ""},
		{repos.Ready, "running running", "ok", "2 of 2 running", ""},
		{repos.Ready, "running partial running sleeping stopped", "ok", "2 of 5 running", "2 running, 1 partial, 1 sleeping"},
		{repos.Ready, "partial", "attention", "Partial", ""},
		{repos.Ready, "stopped", "off", "Stopped", ""},
		{repos.Ready, "sleeping stopped", "off", "1 sleeping", ""},
		{repos.NeedsLearn, "", "off", "Not set up", "why"},
		{repos.Unknown, "stopped", "off", "Not set up", "why"},
		{repos.NeedsLearn, "sleeping", "off", "Not set up", "why"},
		{repos.NeedsLearn, "running", "ok", "Running", ""},
		{repos.Draft, "stopped", "attention", "Setup unverified", "why"},
		{repos.Draft, "unknown", "attention", "Unknown", ""},
	} {
		var views []inventory.View
		for _, s := range strings.Fields(c.states) {
			views = append(views, stateOf(s))
		}
		if got := repoState(repos.Repo{Readiness: c.readiness, ReadinessReason: "why"}, views); got.Class != c.class || got.Label != c.label || got.Title != c.more || got.Glyph == "" {
			t.Errorf("%s, %q: %+v, want %+v", c.readiness, c.states, got, c)
		}
	}
}

// The head has the name, the state, what to do with the repository, and an address for
// each tab.
func TestRepositoryHead(t *testing.T) {
	html := repositoryHTML(t, repositoryOf("startup", func(p *repositoryPage) {
		p.Worktrees, p.Branches = make([]repos.Worktree, 2), make([]repos.Branch, 3)
		p.Live = liveView{Show: true, Enabled: true, State: "ok", Repo: p.Path}
		p.Chip.Title = "why <so>"
	}))
	lacks(t, "the head", html, `<div data-part="rp-head">`, `<a href="#repos" data-key="rp/R/crumb">Repositories</a>`, `<h1 class="bp-name" tabindex="-1" data-key="rp/R/name" data-name="acme web" data-ready="1">acme web</h1>`,
		`<div class="bp-state"><span class="state state-off" title="why &lt;so&gt;">Ready</span></div>`, `<span class="mono" title="R">R</span>`, `role="switch" class="switch" aria-checked="true" data-live-op="off" data-repo="R" data-key="rp/R/live" aria-label="Live mode"><span class="switch-label">Live</span>`,
		`data-repo-action="fetch" data-repo="R"`, `data-copy="R"`, `data-rescan>`, `Verify with your agent&hellip;`, `class="btn btn-primary" data-key="rp/R/start" data-start-branch="R">Start a branch</button>`,
		`<a href="#project/acme%20web?path=%2Fsrc%2Facme&#43;web" data-key="rp/R/tab/branches">Branches <span class="tab-n">5</span></a>`, `<a href="#project/acme%20web/startup?path=%2Fsrc%2Facme&#43;web" data-key="rp/R/tab/startup" aria-current="page">Startup</a>`)
	if strings.Contains(html, `data-part="rp-branches"`) || strings.Contains(html, `data-part="rp-config"`) || strings.Count(html, `aria-current="page"`) != 2 {
		t.Errorf("one tab, and the name in the breadcrumb:\n%s", html)
	}
	for _, tab := range repoTabs {
		html, at := repositoryHTML(t, repositoryOf(tab, nil)), "#project/acme%20web/"+tab
		if tab == "branches" {
			at = "#project/acme%20web"
		}
		if lacks(t, tab, html, `<a href="`+at+`?path=%2Fsrc%2Facme&#43;web" data-key="rp/R/tab/`+tab+`" aria-current="page">`); strings.Count(html, `aria-current="page"`) != 2 {
			t.Errorf("%s: another tab is the current one too:\n%s", tab, html)
		}
	}
	html = repositoryHTML(t, repositoryOf("branches", func(p *repositoryPage) {
		p.Ready, p.Live = false, liveView{Show: true, State: "elsewhere", Repo: p.Path}
	}))
	lacks(t, "nobody set it up", html, `data-ready=""`, `aria-checked="false" data-live-op="on"`, `disabled title="Another dashboard runs live mode"`, "Set up with your agent&hellip;")
	if strings.Contains(html, "data-start-branch=\"R\">") {
		t.Errorf("it cannot start:\n%s", html)
	}
	if html = repositoryHTML(t, repositoryOf("branches", nil)); strings.Contains(html, "switch") {
		t.Errorf("a build without live mode:\n%s", html)
	}
}

// What waits for a person is on every tab, one notice for each thing.
func TestRepositoryNotices(t *testing.T) {
	named := regexp.MustCompile(`data-notice="([a-z-]+)"`)
	for name, c := range map[string]struct {
		set     func(*repositoryPage)
		notices string
		want    []string
	}{
		"nothing":     {nil, "", nil},
		"not set up":  {func(p *repositoryPage) { p.Ready, p.ReadinessReason = false, "nobody <looked>" }, "setup", []string{"stackfork does not know how acme web starts", "nobody &lt;looked&gt;", `learn-btn" data-key="rp/R/setup" data-repo="R" data-name="acme web" data-prompt="Using stackfork`}},
		"broken file": {func(p *repositoryPage) { p.Plan = &planView{LoadError: "bad <json>"} }, "plan", []string{"stackfork cannot read how it starts", `title="bad &lt;json&gt;">bad &lt;json&gt;<`}},
		"a plan with problems": {func(p *repositoryPage) {
			p.Plan = &planView{Refusal: "no entry", Gap: "b.yaml", NeedsTrust: true, TrustTitle: "2 host steps", Diff: []string{"+ <web>", "+ api"}}
		}, "refusal gap trust", []string{"A start would be refused", "no entry", "A worktree prepares with fewer Compose files", "b.yaml", "2 host steps", `data-run="stackfork --root &#39;R&#39; plan --trust"`, "&#43; &lt;web&gt;\n&#43; api</pre>"}},
		"hybrid steps that this mode does not run": {func(p *repositoryPage) { p.Plan = &planView{Diff: []string{"+ web"}} }, "", nil},
		"host steps that are trusted":              {func(p *repositoryPage) { p.Plan = &planView{NeedsTrust: true} }, "", nil},
		"live mode paused": {func(p *repositoryPage) {
			p.Live = liveView{Show: true, State: "paused", Reason: "it failed", Diff: []string{"no"}}
		}, "live", []string{"Live mode is paused", "it failed", `data-live-op="resume" data-repo="R" data-key="rp/R/live/resume"`}},
		"paused for trust": {func(p *repositoryPage) {
			p.Live = liveView{Show: true, State: "paused", Kind: "trust", Diff: []string{"+ web"}}
		}, "live", []string{`data-key="rp/R/live/trust" data-run="stackfork --root &#39;R&#39; plan --trust"`, "&#43; web</pre>"}},
	} {
		for _, tab := range repoTabs {
			html := repositoryHTML(t, repositoryOf(tab, c.set))
			html = html[strings.Index(html, `data-part="rp-notices"`):]
			var got []string
			for _, m := range named.FindAllStringSubmatch(html, -1) {
				got = append(got, m[1])
			}
			if strings.Join(got, " ") != c.notices {
				t.Errorf("%s, %s: %v", name, tab, got)
			}
			lacks(t, name+", "+tab, html, c.want...)
			if name == "live mode paused" && strings.Contains(html, "<pre") {
				t.Errorf("only a pause for trust has steps:\n%s", html)
			}
		}
	}
}

// A row has one button for what to do first, and the rest in its menu.
func TestRepositoryBranches(t *testing.T) {
	env := func(state string, set func(*inventory.Instance)) *branchRow {
		i := with(inst("acme web", "P", "fix/one", state, false, time.Now()), func(i *inventory.Instance) {
			i.Root = "/src/acme web/.worktrees/one"
			if set != nil {
				set(i)
			}
		})
		return &branchRow{Instance: i, Commands: cliCommands(i)}
	}
	silent := env("stopped", nil)
	silent.View = inventory.Decide(silent.Instance, inventory.Facts{Now: time.Now()})
	row := func(set func(*repoRow)) repoRow {
		r := repoRow{Name: "fix/one", Ref: "fix/one", Place: ".worktrees/one", Path: "/src/acme web/.worktrees/one", Sync: "up to date", Commit: time.Now().Add(-49 * time.Hour)}
		set(&r)
		return r
	}
	const first = `data-key="rp/R/R/.worktrees/one/first"`
	for name, c := range map[string]struct {
		row        repoRow
		ready      bool
		want, lack []string
	}{
		"it runs": {row(func(r *repoRow) {
			r.Env, r.Run, r.Dirty = env("running", nil), &runRow{Run: madeRun(7, "cli", "start-env", runs.Succeeded, "up succeeded")}, true
		}), true,
			[]string{`<article class="twig rp-row fork-1 node-on" data-of="tree" data-project="P" aria-label="fix/one">`, `<h3 class="twig-branch" title="fix/one"><a href="#environment/P" data-key="rp/R/R/.worktrees/one/page">fix/one</a></h3><span class="tag tag-attention"`,
				`<span class="twig-address mono" title="R/.worktrees/one">.worktrees/one</span>`, `<div class="twig-state"><span class="state state-ok">Running</span></div>`, `<a href="#environment/P/runs/7" data-key="rp/R/R/.worktrees/one/run"><span class="state state-ok">Succeeded</span><span class="bp-note">run 7, 2 h ago</span></a>`,
				`<span class="sr-only">Sync </span>up to date`, `<span class="sr-only">Last commit </span>2 d ago`, `<a class="btn btn-small" href="#environment/P" data-key="rp/R/R/.worktrees/one/show"`, `data-run="git -C &#39;R&#39; worktree remove &#39;R/.worktrees/one&#39;"`, `data-key="P/menu/`,
				`data-key="rp/R/R/.worktrees/one/menu" aria-haspopup="menu" aria-expanded="false" aria-label="More actions for fix/one" title="More actions"></button><div class="menu" role="menu" hidden>`},
			[]string{first, "No run yet"}},
		"its seed failed": {row(func(r *repoRow) {
			r.Env = env("running", func(i *inventory.Instance) { i.SeedCommand = "npm run seed" })
		}), true, []string{`>Running</span><span class="state-problem">Seed failed</span></div>`}, nil},
		"it sleeps and has no address": {row(func(r *repoRow) {
			r.Env = env("stopped", func(i *inventory.Instance) { i.Sleeping = true })
		}), true, []string{first + ` data-action="up" data-project="P">Start manually</button>`}, []string{`data-repo-action="start"`}},
		"it stopped": {row(func(r *repoRow) { r.Env = env("stopped", nil) }), true, []string{"node-off", first + ` data-repo-action="start" data-repo="R" data-path="R/.worktrees/one" data-branch="fix/one" aria-label="Start fix/one">Start</button>`, "No run yet"}, nil},
		"half of it": {row(func(r *repoRow) { r.Env = env("missing-branch", nil) }), true, []string{`data-key="rp/R/R/.worktrees/one/show"`}, []string{first}},
		"it sleeps": {row(func(r *repoRow) {
			r.Env = env("stopped", func(i *inventory.Instance) { i.Sleeping, i.WakeURL = true, "http://one.localhost" })
		}), true, []string{"node-sleep", `<a class="btn btn-small" href="http://one.localhost" target="_blank" rel="noopener" ` + first + `>Wake</a>`}, nil},
		"it starts": {row(func(r *repoRow) {
			r.Env = env("stopped", func(i *inventory.Instance) {
				i.LastRun = &inventory.LastRun{ID: 9, Command: "start-env", Outcome: "running"}
			})
		}), true, []string{`href="#environment/P/runs/9" ` + first + `>View run</a>`}, []string{"data-repo-action=\"start\""}},
		"silent":               {row(func(r *repoRow) { r.Env = silent }), true, []string{first + ` disabled title="Docker does not answer">Start</button>`}, []string{"data-repo-action=\"start\""}},
		"not set up":           {row(func(r *repoRow) { r.Env = env("stopped", nil) }), false, []string{first + ` disabled title="Set up this repository first">Start</button>`}, []string{"data-repo-action=\"start\""}},
		"never ran":            {row(func(r *repoRow) { r.Name, r.Ref = "detached @ 07c0f1a", "detached-07c0f1ab99" }), true, []string{`node-none" data-of="tree" aria-label=`, `title="detached-07c0f1ab99">detached @ 07c0f1a</h3>`, "No environment", first + ` data-start-branch="R" data-branch="detached-07c0f1ab99" data-name="detached @ 07c0f1a" data-path="R/.worktrees/one" aria-label="Start detached @ 07c0f1a">Start</button>`, `/menu/path" data-copy="R/.worktrees/one"`, `/menu/cd" data-copy="cd &#39;R/.worktrees/one&#39;"`, "/menu/remove-tree"}, []string{"/menu/wt"}},
		"not checked":          {row(func(r *repoRow) { r.Path, r.Place, r.Last = "", "no worktree", true }), true, []string{`data-of="other" data-last="1"`, `data-key="rp/R/fix/one/first" data-start-branch="R" data-branch="fix/one" data-name="fix/one" aria-label="Start fix/one">`, `data-repo-action="worktree-add" data-repo="R" data-branch="fix/one" data-confirm="Create the worktree .worktrees/fix-one without starting it?"`, `data-copy="fix/one"`, "A start of a branch without a worktree creates one"}, []string{"/menu/cd", "/menu/remove-tree"}},
		"and nobody set it up": {row(func(r *repoRow) { r.Path = "" }), false, []string{`data-key="rp/R/fix/one/first" disabled title="Set up this repository first"`}, []string{"worktree-add", "data-start-branch"}},
		"the trunk":            {row(func(r *repoRow) { r.Main, r.Env = true, env("running", nil) }), true, []string{`class="twig rp-row twig-trunk node-on"`}, []string{"/menu/remove-tree", "fork-line"}},
		"its notes": {row(func(r *repoRow) {
			r.Live = &worktreeLive{Behind: "Behind, not updated", Note: "2 <commits>", Command: "git -C '/x' pull"}
			r.Cleanup = &inventory.CleanupNote{Repo: "/src/acme web", Path: "/w", Branch: "fix/one", Title: "PR #4 merged", Ask: "suggest"}
		}), true, []string{`data-notice="live-row"`, "Behind, not updated", "2 &lt;commits&gt;", `data-copy="git -C &#39;/x&#39; pull"`, "PR #4 merged"}, nil},
		"switched": {row(func(r *repoRow) { r.Live = &worktreeLive{Switched: true} }), true, []string{"Branch switched"}, []string{"Copy command"}},
	} {
		html := repositoryHTML(t, repositoryOf("branches", func(p *repositoryPage) { p.Ready, p.Rows = c.ready, []repoRow{c.row} }))
		html = html[strings.Index(html, `data-part="rp-branches"`):]
		lacks(t, name, html, c.want...)
		for _, no := range c.lack {
			if strings.Contains(html, no) {
				t.Errorf("%s: the page has %q\n%s", name, no, html)
			}
		}
	}

	// the filters count, and two branches that differ only in their place have keys of their own
	html := repositoryHTML(t, repositoryOf("branches", func(p *repositoryPage) {
		p.Rows = []repoRow{row(func(r *repoRow) { r.Main = true }), row(func(r *repoRow) { r.Path += "2" }), row(func(r *repoRow) { r.Path = "" })}
	}))
	lacks(t, "the bar", html, `<button type="button" class="pill" data-rp-filter="all" data-key="rp/R/filter/all" aria-pressed="true">All<span class="pill-n">3</span></button>`,
		`<button type="button" class="pill" data-rp-filter="tree" data-key="rp/R/filter/tree" aria-pressed="false">With a worktree<span class="pill-n">2</span></button>`,
		`<button type="button" class="pill" data-rp-filter="other" data-key="rp/R/filter/other" aria-pressed="false">Other branches<span class="pill-n">1</span></button>`,
		`<p id="rp-none" class="none" hidden>No branch here. <button type="button" class="btn btn-small" data-rp-filter="all">Show all</button></p>`, "Never fetched", `data-key="rp/R/fetch" data-repo-action="fetch" data-repo="R"`)
	if html = repositoryHTML(t, repositoryOf("branches", func(p *repositoryPage) { p.Rows = []repoRow{row(func(*repoRow) {})} })); strings.Contains(html, "creates one in") {
		t.Errorf("every branch has a worktree:\n%s", html)
	}
}

// Configuration is one row for each thing, with what it is and how to change it.
func TestRepositoryConfiguration(t *testing.T) {
	section := func(html, id string) string {
		i := strings.Index(html, `aria-labelledby="`+id+`"`)
		if i < 0 {
			return ""
		}
		return html[i : i+strings.Index(html[i:], "</section>")]
	}
	modes := []cleanupMode{{"off", "do nothing"}, {"suggest", "suggest a cleanup"}, {"auto", "clean up by itself"}}
	for name, c := range map[string]struct {
		set     func(*repositoryPage)
		section string
		want    []string
		lack    []string
	}{
		"an entry":          {func(p *repositoryPage) { p.Entry = &entryView{State: "recorded", Target: "app:3000"} }, "rp-entry-h", []string{"app:3000</code>", ">Recorded<"}, []string{"Copy the command"}},
		"a guessed entry":   {func(p *repositoryPage) { p.Entry = &entryView{State: "guessed", Target: "app:3000"} }, "rp-entry-h", []string{"app:3000</code>", ">Guessed<", "Copy the command that records it"}, nil},
		"no recorded entry": {func(p *repositoryPage) { p.Entry = &entryView{State: "guessed"} }, "rp-entry-h", []string{"Nobody recorded one.", "Copy the command that records it"}, []string{"Guessed"}},
		"no entry":          {func(p *repositoryPage) { p.Entry = &entryView{State: "none"} }, "rp-entry-h", []string{"This repository has no web entry."}, []string{"Copy the command"}},
		"nobody knows":      {nil, "rp-entry-h", []string{"Not known yet."}, nil},
		"two modes":         {func(p *repositoryPage) { p.Plan = &planView{Mode: "hybrid", Modes: []string{"container", "hybrid"}} }, "rp-mode-h", []string{`value="container" data-mode-for="R" data-key="rp/R/mode/container"><span>Container`, `value="hybrid" data-mode-for="R" data-key="rp/R/mode/hybrid" checked><span>Hybrid`}, []string{"Host steps"}},
		"one mode":          {func(p *repositoryPage) { p.Plan = &planView{Mode: "container", Modes: []string{"container"}} }, "rp-mode-h", []string{"<span>Container</span>"}, []string{"data-mode-for"}},
		"another mode": {func(p *repositoryPage) {
			p.Plan = &planView{Mode: "hybrid", Modes: []string{"container"}, Unsupported: true}
		}, "rp-mode-h", []string{`data-mode-for="R"`, "hybrid is not a mode of its startup steps"}, nil},
		"steps without trust": {func(p *repositoryPage) {
			p.Plan = &planView{Mode: "container", Modes: []string{"container"}, Diff: []string{"+ web"}}
		}, "rp-mode-h", []string{"Not trusted on this machine", `data-key="rp/R/mode/trust" data-run="stackfork --root &#39;R&#39; plan --trust"`}, nil},
		"steps with trust": {func(p *repositoryPage) {
			p.Plan = &planView{Mode: "hybrid", Modes: []string{"hybrid"}, NeedsTrust: true}
		}, "rp-mode-h", []string{`<span class="bp-note">Host steps</span><span class="state state-ok">Trusted on this machine</span>`}, []string{"plan --trust"}},
		"code changes": {func(p *repositoryPage) {
			p.Reload = []repoReload{{"app", "node", "hot reload", "it <reloads>", "", "recorded"}, {"api", "service", "rebuild on change", "", "slow & big", "found by the scan, not confirmed"}}
		}, "rp-reload-h", []string{`data-kind="node"`, `<span>app</span><span class="tag" title="it &lt;reloads&gt;">hot reload</span><span class="bp-note">recorded</span>`, "found by the scan, not confirmed. slow &amp; big"}, []string{"Not known yet"}},
		"no code changes": {nil, "rp-reload-h", []string{"Not known yet. Your agent records it"}, nil},
		"live mode off": {func(p *repositoryPage) {
			p.Live = liveView{Show: true, Repo: p.Path, State: "off", Chip: chipView{Class: "off", Glyph: glyphOff, Label: "Off"}}
		}, "rp-live-h", []string{`aria-checked="false" data-live-op="on" data-repo="R" data-key="rp/R/config/live"`, `<span class="state state-off">Off</span>`}, []string{"<select"}},
		"live mode, clean up later": {func(p *repositoryPage) {
			p.CleanupModes = modes
			p.Live = liveView{Show: true, Enabled: true, Repo: p.Path, State: "busy", Chip: chipView{Class: "busy", Glyph: glyphBusy, Label: "Reconciling…", Title: "a live run"}, Setting: config.Cleanup{Mode: "auto", GraceHours: 24, DeleteBranch: true}}
		}, "rp-live-h", []string{`<span class="state state-busy" title="a live run">Reconciling…</span>`, `<select data-cleanup-for="R" data-key="rp/R/cleanup"><option value="off">do nothing</option><option value="suggest">suggest a cleanup</option><option value="auto" selected>clean up by itself</option>`, `value="24" data-cleanup-grace`, `data-cleanup-delete data-key="rp/R/cleanup/delete" checked>`}, nil},
		"live mode, suggest": {func(p *repositoryPage) {
			p.CleanupModes, p.Live = modes, liveView{Show: true, Enabled: true, Setting: config.Cleanup{Mode: "suggest"}}
		}, "rp-live-h", []string{`<option value="suggest" selected>`, `data-cleanup-delete`}, []string{"data-cleanup-grace", " checked>"}},
		"live mode, keep": {func(p *repositoryPage) {
			p.CleanupModes, p.Live = modes, liveView{Show: true, Enabled: true, Setting: config.Cleanup{Mode: "off"}}
		}, "rp-live-h", []string{`<option value="off" selected>`}, []string{"data-cleanup-grace", "data-cleanup-delete"}},
		"secrets": {func(p *repositoryPage) {
			p.Secrets = []secretView{{secretJSON: secretJSON{SecretRow: lifecycle.SecretRow{Name: "NPM_<TOKEN>", Hint: "for npm", Reference: "op://a/b", Source: "folder", From: "~/x"}, CanSet: true}, Repo: p.Path, Chip: chipView{Class: "ok", Glyph: glyphOK, Label: "Set"}, SetCmd: "set it", MapCmd: "map it", Unmap: "unmap it"},
				{secretJSON: secretJSON{SecretRow: lifecycle.SecretRow{Name: "B"}}, MapCmd: "map B", Chip: chipView{Class: "off", Glyph: glyphOff, Label: "Missing"}}}
		}, "rp-secrets-h", []string{`<span class="mono">NPM_&lt;TOKEN&gt;</span><span class="bp-note">for npm</span>`, `title="folder: ~/x">op://a/b</code>`, `<span class="state state-ok">Set</span>`, `data-secret-set data-repo="R" data-name="NPM_&lt;TOKEN&gt;"`, `data-copy="set it"`, `data-copy="map it"`, `data-copy="unmap it"`, "not mapped on this machine", `data-secrets-check data-repo="R" data-key="rp/R/secret/check"`, `data-secret-add data-repo="R" data-name="acme web" data-key="rp/R/secret/add"`}, []string{"No secrets."}},
		"no secrets": {nil, "rp-secrets-h", []string{"No secrets. Add one", "data-secret-add"}, []string{"data-secrets-check", "<table"}},
		"steps": {func(p *repositoryPage) {
			p.SetUp, p.Plan = "verified 3 d ago", &planView{Mode: "container", Steps: 3}
		}, "rp-steps-h", []string{"3 steps, verified 3 d ago", `href="#project/acme%20web/startup?path=`, "Verify with your agent"}, nil},
		"borrowed steps": {func(p *repositoryPage) {
			p.SetUp, p.Plan = "verified today", &planView{Mode: "container", From: "from worktree one (verified)", Steps: 1}
		}, "rp-steps-h", []string{"1 step, from worktree one (verified)<"}, []string{"today"}},
		"no steps": {func(p *repositoryPage) { p.SetUp, p.Ready = "nobody recorded them yet", false }, "rp-steps-h", []string{">nobody recorded them yet<", "Set up with your agent"}, nil},
	} {
		html := section(repositoryHTML(t, repositoryOf("configuration", c.set)), c.section)
		lacks(t, name, html, c.want...)
		for _, no := range c.lack {
			if strings.Contains(html, no) {
				t.Errorf("%s: the page has %q\n%s", name, no, html)
			}
		}
	}
	html := repositoryHTML(t, repositoryOf("configuration", func(p *repositoryPage) { p.Plan = &planView{LoadError: "x"} }))
	if section(html, "rp-mode-h") != "" || section(html, "rp-live-h") != "" {
		t.Errorf("a plan that nobody can read has no mode, and this build no live mode:\n%s", html)
	}
}

func TestRepositorySetUp(t *testing.T) {
	repo := repos.Repo{Path: t.TempDir()}
	envs := []inventory.Instance{{Services: []inventory.Service{{Name: "app", Kind: "node"}, {Name: "host:web", Label: "web", Host: &inventory.HostInfo{}, Kind: "host"}}}}
	save := func(k *knowledge.Knowledge) {
		t.Helper()
		k.Schema = knowledge.CurrentSchema
		if err := k.Save(filepath.Join(repo.Path, ".stackfork", "knowledge.json")); err != nil {
			t.Fatal(err)
		}
	}
	if reload, says := repoSetUp(repo, envs); reload != nil || says != "nobody recorded them yet" {
		t.Errorf("%v %q", reload, says)
	}
	k := &knowledge.Knowledge{Status: knowledge.StatusDraft, Reload: []knowledge.Reload{{Service: "app", Mode: "hot", Note: "vite"}, {Service: "api", Mode: "rebuild", Proposed: true}}}
	save(k)
	reload, says := repoSetUp(repo, envs)
	if says != "not verified yet" || len(reload) != 2 || reload[0].Kind != "node" || reload[0].From != "recorded" || reload[0].Note != "vite" || reload[0].Label == "" || reload[1].Kind != "service" || reload[1].From != "found by the scan, not confirmed" {
		t.Errorf("%+v %q", reload, says)
	}
	for days, want := range map[int]string{0: "verified today", 1: "verified yesterday", 5: "verified 5 d ago"} {
		k.Status, k.Verification = knowledge.StatusVerified, &knowledge.Verification{RecipeHash: k.Plan.ExecutionHash(), RunID: 1, Mode: knowledge.ModeContainer, Date: time.Now().AddDate(0, 0, -days).Format(time.DateOnly)}
		save(k)
		if _, says := repoSetUp(repo, nil); says != want {
			t.Errorf("%d days: %q, want %q", days, says, want)
		}
	}
	k.Status = knowledge.StatusDraft
	save(k)
	if _, says := repoSetUp(repo, nil); says != "not verified yet" {
		t.Errorf("somebody changed the steps after they were verified: %q", says)
	}
	k.Status, k.Verification.Date = knowledge.StatusVerified, "last week"
	save(k)
	if _, says := repoSetUp(repo, nil); says != "verified" {
		t.Errorf("%q", says)
	}
}

func TestSyncText(t *testing.T) {
	for want, c := range map[string]struct {
		ahead, behind int
		upstream      string
	}{"no upstream": {2, 1, ""}, "up to date": {0, 0, "o/a"}, "2 ahead": {2, 0, "o/a"}, "1 behind": {0, 1, "o/a"}, "2 ahead, 1 behind": {2, 1, "o/a"}} {
		if got := syncText(c.ahead, c.behind, c.upstream); got != want {
			t.Errorf("%+v: %q, want %q", c, got, want)
		}
	}
}

// Git writes FETCH_HEAD when it asks a remote.
func TestFetched(t *testing.T) {
	p := repositoryOf("branches", func(p *repositoryPage) { p.Path = t.TempDir() })
	if got := p.Fetched(); got != "Never fetched" {
		t.Error(got)
	}
	at := filepath.Join(p.Path, ".git", "FETCH_HEAD")
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(at, time.Now(), time.Now().Add(-3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := p.Fetched(); got != "Fetched 3 h ago" {
		t.Error(got)
	}
}
