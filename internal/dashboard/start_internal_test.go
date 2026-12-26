package dashboard

import (
	"bytes"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// startText is the dialog as a person reads it, one line for each branch.
func startText(v startView) string {
	b := []string{fmt.Sprintf("%d run, silent %v, no proxy %v", v.Running, v.Silent, v.NoProxy)}
	for _, c := range v.Choices {
		b = append(b, fmt.Sprintf("%s [%s %d] %s, %s: %s, %s, %s", c.Name, c.Node, c.Lane, c.Note, c.When, c.Do, c.Where, c.Address)+
			strings.TrimRight(fmt.Sprintf(" | %s | %s | %s | %s", c.Branch, c.Path, c.Project, c.Sleep), " |"))
	}
	return strings.Join(b, "\n")
}

func TestStartOf(t *testing.T) {
	now := time.Now()
	ago := func(days int) time.Time { return now.Add(-time.Duration(days) * 24 * time.Hour) }
	of := func(project, branch, state string, lane int, set func(*inventory.Instance)) inventory.Instance {
		i := inst("acme-web", project, branch, state, false, now)
		i.Lane, i.Hostname, i.Root = lane, project+".localhost", "/src/acme-web/.worktrees/"+project
		if set != nil {
			set(&i)
		}
		return decided(i)
	}
	inv := inventory.Inventory{Docker: inventory.DockerStatus{Reachable: true}, Proxy: inventory.ProxyStatus{Running: true, Port: 8088}, Instances: []inventory.Instance{
		inst("acme-web", "main-1", "main", "running", true, now), of("old", "fix/old", "stopped", 3, nil), of("half", "fix/half", "partial", 1, nil),
		of("nap", "spike/nap", "stopped", 2, func(i *inventory.Instance) {
			i.Sleeping, i.WakeURL, i.IdleMinutes = true, "http://localhost:27461/app", 45
		}),
		of("taken", "x", "running", 4, func(i *inventory.Instance) { i.Hostname, i.App = "acme-web-docs-readme.localhost", "other" }),
		of("just-now", "just/now", "running", 0, nil), of("lost-tree", "lost/tree", inventory.StateMissingCheckout, 0, nil),
		// the same name in another repository, and what the checkout of new/one had before
		of("elsewhere", "chore/deps", "running", 0, func(i *inventory.Instance) { i.Root = "/src/other/.worktrees/chore-deps" }), of("new", "before/one", "running", 0, nil),
	}}
	tree := func(dir, branch string, days int) repos.Worktree {
		return repos.Worktree{Path: "/src/acme-web/.worktrees/" + dir, Branch: branch, LastCommit: ago(days)}
	}
	main := tree("", "main", 0)
	main.Path, main.Main = "/src/acme-web", true
	repo := repos.Repo{Name: "acme-web", Path: "/src/acme-web", Readiness: repos.Ready,
		Branches:  []repos.Branch{{Name: "docs/readme", LastCommit: ago(6)}, {Name: "chore/deps", LastCommit: ago(3)}, {Name: "just/now", LastCommit: ago(0)}, {Name: "lost/tree", LastCommit: ago(20)}},
		Worktrees: []repos.Worktree{main, tree("nap", "spike/nap", 1), tree("old", "fix/old", 9), tree("half", "fix/half", 1), tree("new", "new/one", 2), tree("sha", "detached-07c0f1ab99", 2)}}
	hash := regexp.MustCompile(`-[0-9a-f]{6}\.localhost`) // the short name is the one of another environment
	got := hash.ReplaceAllString(startText(startOf(repo, inv, &config.Config{})), "-HASH.localhost")
	want := `3 run, silent false, no proxy false
chore/deps [none 0] not checked out, 3 d ago: Start, Creates .worktrees/chore-deps, acme-web-chore-deps.localhost:8088 | chore/deps
docs/readme [none 0] not checked out, 6 d ago: Start, Creates .worktrees/docs-readme, acme-web-docs-readme-HASH.localhost:8088 | docs/readme
lost/tree [none 0] not checked out, 2 w ago: Start, Creates .worktrees/lost-tree, lost-tree.localhost:8088 | lost/tree |  |  | 0
detached @ 07c0f1a [none 0] checked out, 2 d ago: Start, Uses .worktrees/sha, acme-web-sha.localhost:8088 | detached-07c0f1ab99 | /src/acme-web/.worktrees/sha
new/one [none 0] checked out, 2 d ago: Start, Uses .worktrees/new, acme-web-new.localhost:8088 | new/one | /src/acme-web/.worktrees/new
fix/old [off 3] stopped, 1 w ago: Start, Uses .worktrees/old, old.localhost:8088 | fix/old | /src/acme-web/.worktrees/old |  | 0
spike/nap [sleep 2] sleeping, wakes instead: Wake, Uses .worktrees/nap, localhost:27461/app | spike/nap |  | nap | 45`
	if got != want {
		t.Errorf("\n%s\nwant\n%s", got, want)
	}

	// the main checkout has no other folder, and its address has the name once. Without the
	// proxy nobody knows the port.
	repo.Branches, repo.Worktrees = nil, []repos.Worktree{{Path: "/src/acme-web", Branch: "main", Main: true, LastCommit: ago(1)}}
	if got := startText(startOf(repo, inventory.Inventory{}, nil)); got != "0 run, silent true, no proxy true\nmain [none 0] checked out, 1 d ago: Start, Uses the main checkout, acme-web.localhost | main | /src/acme-web" {
		t.Errorf("%s", got)
	}
}

// The plan of a checkout says how it can start and at which address. A worktree without a
// plan of its own has the one of the main checkout.
func TestStartPlans(t *testing.T) {
	main := t.TempDir()
	own, without := filepath.Join(main, ".worktrees", "own"), filepath.Join(main, ".worktrees", "without")
	up, web := knowledge.Step{ID: "up", Kind: knowledge.KindComposeUp}, knowledge.Step{ID: "web", Kind: knowledge.KindHost, Name: "web", Cmd: "npm run dev", Modes: []string{"hybrid"}}
	prepare := knowledge.Step{ID: "prepare", Kind: knowledge.KindPrepare, Args: []string{"-f", "c.yaml", "--hostname", "first.localhost", "--hostname", "special.localhost"}}
	hybrid := &config.Config{}
	if err := hybrid.SetRepoMode(main, "hybrid"); err != nil {
		t.Fatal(err)
	}
	record := func(root string, steps ...knowledge.Step) {
		t.Helper()
		k := &knowledge.Knowledge{Schema: knowledge.CurrentSchema, Plan: knowledge.Plan{Status: knowledge.PlanRecorded, Steps: steps}}
		if err := k.Save(filepath.Join(root, ".stackfork", "knowledge.json")); err != nil {
			t.Fatal(err)
		}
	}
	repo := repos.Repo{Name: "a", Path: main, Branches: []repos.Branch{{Name: "new"}},
		Worktrees: []repos.Worktree{{Path: main, Branch: "main", Main: true}, {Path: own, Branch: "own"}, {Path: without, Branch: "without"}}}
	plans := func(cfg *config.Config) string {
		var out []string
		v := startOf(repo, inventory.Inventory{Instances: []inventory.Instance{{Project: "sf-x", Root: main, Branch: "main", Hostname: "had.localhost", State: inventory.StateStopped, View: inventory.View{State: inventory.StateStopped}}}}, cfg)
		for _, c := range v.Choices {
			out = append(out, fmt.Sprint(c.Name, " ", c.Modes, " ", c.Mode, " ", strings.Replace(c.Address, filepath.Base(main), "A", 1)))
		}
		return strings.Join(append(out, fmt.Sprint(v.BothModes())), "\n")
	}
	for _, c := range []struct {
		name string
		set  func()
		cfg  *config.Config
		want string
	}{
		{"nobody recorded one", func() {}, nil, "new [container] container A-new.localhost\nown [container] container A-own.localhost\nwithout [container] container A-without.localhost\nmain [container] container had.localhost\nfalse"},
		{"both, and one of its own", func() { record(main, up, web); record(own, prepare, up) }, &config.Config{},
			"new [container hybrid] container A-new.localhost\nown [container] container special.localhost\nwithout [container hybrid] container A-without.localhost\nmain [container hybrid] container had.localhost\ntrue"},
		{"hybrid is the usual one here", func() {}, hybrid,
			"new [container hybrid] hybrid A-new.localhost\nown [container] container special.localhost\nwithout [container hybrid] hybrid A-without.localhost\nmain [container hybrid] hybrid had.localhost\ntrue"},
		{"one that runs only hybrid", func() {
			k := &knowledge.Knowledge{Schema: knowledge.CurrentSchema, Plan: knowledge.Plan{Status: knowledge.PlanRecorded, Modes: []string{"hybrid"}, Steps: []knowledge.Step{up, web}}}
			if err := k.Save(filepath.Join(own, ".stackfork", "knowledge.json")); err != nil {
				t.Fatal(err)
			}
		}, &config.Config{},
			"new [container hybrid] container A-new.localhost\nown [hybrid] hybrid A-own.localhost\nwithout [container hybrid] container A-without.localhost\nmain [container hybrid] container had.localhost\ntrue"},
		{"an environment keeps the address that it has", func() { record(main, prepare, up); record(own, up) }, hybrid,
			"new [container] container special.localhost\nown [container] container A-own.localhost\nwithout [container] container special.localhost\nmain [container] container had.localhost\nfalse"},
	} {
		c.set()
		if got := plans(c.cfg); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.name, got, c.want)
		}
	}
}

// The dialog has the ids that start.js knows, and escapes what comes from outside.
func TestStartMarkup(t *testing.T) {
	html := func(v startView) string {
		t.Helper()
		var b bytes.Buffer
		if err := indexTemplate.ExecuteTemplate(&b, "start", v); err != nil {
			t.Fatal(err)
		}
		return icons.ReplaceAllString(b.String(), "")
	}
	v := startView{Repo: repos.Repo{Name: "<a>", Path: "/a"}, Ready: true,
		Repos:   []startRepo{{Path: "/a", Name: "<a>", Folder: "work", Ready: true, Chosen: true}, {Path: "/b", Name: "b"}},
		Choices: []startChoice{{Name: "x/<b>", Note: "not checked out", When: "3 d ago", Node: "none", Do: "Start", Where: "Creates .worktrees/x", Address: "a-x.localhost", Branch: "x/<b>", Modes: []string{"container", "hybrid"}, Mode: "hybrid"}, {Name: "old", Path: "/a/<old>", Modes: []string{"container"}, Mode: "container", Sleep: "0"}, {Name: "nap", Note: "sleeping", When: "wakes instead", Node: "sleep", Lane: 2, Do: "Wake", Project: "sf-1"}}}
	lacks(t, "the dialog", html(v), `<h2 id="start-title">Start a branch</h2><p id="start-text">`, `<option value="/a" data-name="&lt;a&gt;" selected>&lt;a&gt; in work</option><option value="/b" data-name="b">b (not set up)</option>`,
		`<input id="start-find" type="search"`, `value="x/&lt;b&gt;" checked data-do="Start" data-where="Creates .worktrees/x" data-address="a-x.localhost" data-modes="container hybrid" data-mode="hybrid" data-branch="x/&lt;b&gt;">`,
		`<span class="pick-node fork-2 node-sleep" aria-hidden="true"></span><span class="pick-name mono" title="nap">nap</span><span class="pick-note">sleeping</span><span class="pick-when">wakes instead</span>`,
		`data-modes="container" data-mode="container" data-sleep="0" data-path="/a/&lt;old&gt;">`, `data-project="sf-1">`, `id="start-mode" class="start-mode" role="radiogroup" aria-labelledby="start-modes" aria-describedby="start-hint"`, `<input type="radio" name="mode" value="hybrid"><span>Hybrid</span>`, `id="start-sleep" role="switch" class="switch" aria-checked="false"`, `<span id="start-idle">30</span>`,
		`<span>Will open at</span><code id="start-address" class="mono"></code>`, `<p id="start-status" role="status">`, `id="start-error" class="form-error" role="alert"`, `<button type="submit" id="start-do" class="btn btn-primary"><span id="start-word">`)
	v.Silent, v.NoProxy = true, true
	lacks(t, "a silent Docker", html(v), "Docker does not answer", "<span>Will open on its own port at</span>", `class="btn btn-primary" disabled data-off>`)
	v.Choices[0].Modes = v.Choices[1].Modes
	if got := html(v); strings.Contains(got, "start-modes") {
		t.Errorf("one mode is no choice:\n%s", got)
	}
	v.Choices, v.Running = nil, 3
	got := html(v)
	lacks(t, "nothing left", got, "No branch of &lt;a&gt; is left to start. All 3 run already. Make a new one with <code>git branch NAME</code>, then open this again.")
	if strings.Contains(got, "start-do") || strings.Contains(got, "start-find") {
		t.Errorf("there is nothing to start:\n%s", got)
	}
	v.Running = 1
	lacks(t, "the only one runs", html(v), "The one that it has runs already.")
	v.Ready, v.Repo.ReadinessReason = false, "nobody <looked>"
	got = html(v)
	lacks(t, "not set up", got, "stackfork does not know how &lt;a&gt; starts", "nobody &lt;looked&gt;", `learn-btn" data-repo="/a" data-name="&lt;a&gt;" data-prompt="Using stackfork`)
	if strings.Contains(got, "start-do") {
		t.Errorf("it cannot start:\n%s", got)
	}
}

// Every place that starts a branch opens the dialog, and the page has it.
func TestWhereTheStartDialogOpens(t *testing.T) {
	var b bytes.Buffer
	page := pageOf(inventory.Inventory{Docker: inventory.DockerStatus{Reachable: true}, Instances: []inventory.Instance{inst("a<b", "sf-1", "main", "running", true, time.Now())}}, nil)
	if err := indexTemplate.Execute(&b, page); err != nil {
		t.Fatal(err)
	}
	html := icons.ReplaceAllString(b.String(), "")
	lacks(t, "the page", html, `id="start-branch" class="btn btn-primary" data-start-branch title=`, `data-start-branch="/src/a&lt;b" aria-label="Start a branch of a&lt;b"`,
		`data-start-branch="/src/a&lt;b"><span class="menu-label">Start a branch&hellip;</span>`, `href="#project/a%3Cb?path=%2Fsrc%2Fa%3Cb"><span class="menu-label">Show repository</span>`,
		`<dialog id="start" class="modal ask start" aria-labelledby="start-title" aria-describedby="start-text" tabindex="-1"></dialog>`, `<script src="/static/start.js"></script>`)
}
