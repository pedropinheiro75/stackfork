package dashboard

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

func listHTML(t *testing.T, l repositoryList) string {
	t.Helper()
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "repositories-parts", l); err != nil {
		t.Fatal(err)
	}
	return icons.ReplaceAllString(b.String(), "")
}

// The rows come with what runs first, then the newest commit. Each says what the page of
// its repository says, and which filters show it. What ran when the scan looked can be over.
func TestRepositoryList(t *testing.T) {
	now := time.Now()
	tree := func(branches ...string) (out []repos.Worktree) {
		for _, b := range branches {
			out = append(out, repos.Worktree{Branch: b})
		}
		return out
	}
	env := func(repo, branch, state string) inventory.Instance {
		in := decided(inventory.Instance{Project: "sf-" + branch, Repo: repo, Root: repo + "/" + branch, Branch: branch, State: state})
		return in
	}
	all := []repos.Repo{
		{Name: "idle", Path: "/src/idle", Readiness: repos.Ready, Running: 1, LastCommit: now, Worktrees: tree("main")},
		{Name: "web", Path: "/src/acme/web", Group: "acme", Readiness: repos.Ready, LastCommit: now.Add(-time.Hour), Worktrees: tree("main", "detached-0123456789"), Branches: []repos.Branch{{Name: "Fix/Login"}}},
		{Name: "new", Path: "/src/new", DefaultBranch: "main", Readiness: repos.Unknown, ReadinessReason: "nobody <looked>", LastCommit: now.Add(-2 * time.Hour)},
		{Name: "half", Path: "/src/half", Readiness: repos.Draft, LastCommit: now.Add(-3 * time.Hour)},
	}
	insts := []inventory.Instance{env("/src/acme/web", "main", inventory.StateRunning), env("/src/acme/web", "one", inventory.StateStopped), env("/src/idle", "main", inventory.StateStopped), env("/gone", "main", inventory.StateRunning)}
	lives := map[string]liveView{}
	for _, r := range all {
		lives[r.Path] = liveView{Show: true, Repo: r.Path, State: "off"}
	}
	lives["/src/acme/web"] = liveView{Show: true, Enabled: true, Repo: "/src/acme/web", State: "paused", Reason: "it <failed>"}
	lives["/src/new"] = liveView{Show: true, Repo: "/src/new", State: "off"}
	l := repositoryList{Configured: true, Live: true, Rows: listedRepos(all, insts, lives)}
	if all[0].Running != 1 {
		t.Error("the scan is of every request")
	}
	var got []string
	for i, r := range l.Rows {
		got = append(got, strings.Join([]string{r.Name, r.Chip.Label, r.Filters()}, "|"))
		if r.At != i {
			t.Errorf("%s is at %d, says %d", r.Name, i, r.At)
		}
	}
	if want := "web|1 of 2 running|all running live, idle|Stopped|all, new|Not set up|all setup, half|Setup unverified|all setup"; strings.Join(got, ", ") != want {
		t.Errorf("%s\nwant %s", strings.Join(got, ", "), want)
	}
	if w := l.Rows[0]; w.Folder() != "/src/acme" || w.Search != "web /src/acme" || w.BranchNames() != "main\ndetached @ 0123456\nFix/Login" {
		t.Errorf("%q %q %q", w.Folder(), w.Search, w.BranchNames())
	}

	html := listHTML(t, l)
	lacks(t, "the list", html,
		`<div data-part="repos-pills"><button type="button" class="pill" data-repos-filter="all" data-key="repos/filter/all" aria-pressed="true">All<span class="pill-n">4</span></button><button type="button" class="pill" data-repos-filter="running" data-key="repos/filter/running" aria-pressed="false"><span class="led led-ok" aria-hidden="true"></span>Running<span class="pill-n">1</span></button>`,
		`<span class="led led-live" aria-hidden="true"></span>Live<span class="pill-n">1</span>`, `Not set up<span class="pill-n">2</span></button></div>`, `<div data-part="repos-scan"></div>`, `<div data-part="count-repos">4</div>`, `<div class="repo-cols" aria-hidden="true"><span data-col="name">Name</span><span data-col="state">State</span><span data-col="live">Live</span><span data-col="trees">Worktrees</span><span data-col="other">Other branches</span><span data-col="last">Last commit</span></div><div id="repo-rows">`,
		`<article class="repo" data-in="all running live" data-at="0" data-name="web" data-folder="/src/acme" data-search="web /src/acme" data-branches="main`, `aria-label="web">`,
		`<h2><a href="#project/web?path=%2Fsrc%2Facme%2Fweb" data-key="/src/acme/web/page" title="/src/acme/web">web</a></h2><span class="tag repo-hit"></span><span class="tag tag-attention narrow-only">Live paused</span></div><span class="repo-folder mono" title="/src/acme/web">/src/acme</span>`,
		`<span class="state state-ok">1 of 2 running</span>`, `aria-checked="true" data-live-op="off" data-repo="/src/acme/web" data-key="/src/acme/web/live" aria-label="Live mode of web">`, `<span class="tag tag-attention wide-only" title="it &lt;failed&gt;">Paused</span>`,
		`class="repo-n">2<span class="sr-only"> worktrees</span>`, `class="repo-n">1<span class="sr-only"> other branch</span>`, `class="repo-n">1<span class="sr-only"> worktree</span>`, `class="repo-n">0<span class="sr-only"> other branches</span>`, `<span class="sr-only">Last commit </span>1 h ago</div>`,
		`<button type="button" class="btn btn-small" data-key="/src/acme/web/start" data-start-branch="/src/acme/web" aria-label="Start a branch of web">Start&hellip;</button>`,
		`<button type="button" class="btn btn-small btn-primary learn-btn" data-key="/src/new/setup" data-repo="/src/new" data-name="new" data-prompt="Using stackfork`, `<button type="button" class="btn btn-small learn-btn" data-key="/src/half/setup"`,
		`data-key="/src/idle/menu/fetch" data-repo-action="fetch" data-repo="/src/idle"`, `data-key="/src/idle/menu/path" data-copy="/src/idle"`, `<span class="menu-label">Verify with your agent&hellip;</span>`, `<div data-part="repos-list">`, `<p id="repos-none" class="none" hidden>No repository matches. <button type="button" class="btn btn-small" data-repos-all data-key="repos/all">Show all</button></p>`)
	// a row from its first to its last letter: each cell has its place, and each control a name
	_, row, _ := strings.Cut(html, `<article class="repo" data-in="all setup" data-at="2"`)
	row, _, _ = strings.Cut(row, `</article>`)
	if want := ` data-name="new" data-folder="/src" data-search="new /src" data-branches="" aria-label="new"><span class="tree-tile" aria-hidden="true"><svg class="tree-stack" focusable="false"><use href="#i-stack"/></svg></span>` +
		`<div data-col="name"><div class="repo-title"><h2><a href="#project/new?path=%2Fsrc%2Fnew" data-key="/src/new/page" title="/src/new">new</a></h2><span class="tag repo-hit"></span></div><span class="repo-folder mono" title="/src/new">/src</span></div>` +
		`<div data-col="state"><span class="state state-off" title="nobody &lt;looked&gt;">Not set up</span></div><div data-col="live" class="repo-live"></div>` +
		`<div data-col="trees" class="repo-n">0<span class="sr-only"> worktrees</span></div><div data-col="other" class="repo-n">0<span class="sr-only"> other branches</span></div>` +
		`<div data-col="last" class="repo-last" title="` + stamp(all[2].LastCommit) + `"><span class="sr-only">Last commit </span>2 h ago</div>` +
		`<div class="repo-actions"><button type="button" class="btn btn-small btn-primary learn-btn" data-key="/src/new/setup" data-repo="/src/new" data-name="new" data-prompt="P" aria-label="Set up new">Set up</button>` +
		`<div class="menu-anchor"><button type="button" class="icon-btn icon-btn-line" data-key="/src/new/menu" aria-haspopup="menu" aria-expanded="false" aria-label="More actions for new" title="More actions"></button><div class="menu" role="menu" hidden>` +
		`<button type="button" role="menuitem" class="menu-item" tabindex="-1" data-key="/src/new/menu/fetch" data-repo-action="fetch" data-repo="/src/new" title="git fetch --prune, in this repository only"><span class="menu-label">Fetch</span></button>` +
		`<button type="button" role="menuitem" class="menu-item" tabindex="-1" data-key="/src/new/menu/path" data-copy="/src/new" title="/src/new"><span class="menu-label">Copy path</span></button>` +
		`<button type="button" role="menuitem" class="menu-item learn-btn" tabindex="-1" data-key="/src/new/menu/learn" data-repo="/src/new" data-name="new" data-prompt="P"><span class="menu-label">Set up with your agent&hellip;</span></button>` +
		`</div></div><span class="repo-in" aria-hidden="true"></span></div>`; regexp.MustCompile(`data-prompt="Using stackfork[^"]*"`).ReplaceAllString(row, `data-prompt="P"`) != want {
		t.Errorf("%s\nwant %s", row, want)
	}
	keys := map[string]bool{}
	for _, m := range keyOf.FindAllStringSubmatch(html, -1) {
		if keys[m[1]] {
			t.Errorf("two controls have the key %s", m[1])
		}
		keys[m[1]] = true
	}
	// nobody set it up: there is nothing that live mode could update yet
	if keys["/src/new/live"] || !keys["/src/half/live"] || !keys["/src/idle/live"] {
		t.Errorf("the switches of live mode: %v", keys)
	}
	l.Rows[2].Live.Enabled = true
	if !l.Rows[2].HasLive() {
		t.Error("live mode is on: somebody has to be able to turn it off")
	}

	// a filter that shows nothing is no filter, and a scan that somebody asked for says so
	l = repositoryList{Configured: true, Scanning: true, Rows: l.Rows[1:2]}
	html = listHTML(t, l)
	lacks(t, "one that rests", html, `>All<span class="pill-n">1</span></button></div>`, `<div data-part="repos-scan">Scanning the folders&hellip;</div>`, `<span data-col="live"></span>`)
	if strings.Contains(html, `data-repos-filter="running"`) || strings.Contains(html, `data-repos-filter="setup"`) {
		t.Errorf("filters with nothing in them:\n%s", html)
	}
}
