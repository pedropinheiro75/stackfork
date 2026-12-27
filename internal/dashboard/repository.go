package dashboard

import (
	"bytes"
	"cmp"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
)

// A repository has a page of its own: its branches, how it starts, what it uses and how
// it is set up. The address is #project/NAME, /startup, /resources and /configuration, and
// ?path= says which one of two with the same name. As on the page of a branch, the server
// writes the parts for every poll (GET /fragments/repository). repository.js shows them,
// and gives Startup and Resources to the scripts that draw them.

// repositoryPage is what one of its tabs shows.
type repositoryPage struct {
	repos.Repo
	Plan  *planView
	Entry *entryView
	Live  liveView
	Tab   string    // branches, startup, resources or configuration
	Chip  chipView  // what it does, as in the list
	Ready bool      // stackfork knows how it starts
	Rows  []repoRow // of the tab branches

	// of the tab configuration
	Secrets      []secretView
	Reload       []repoReload
	SetUp        string // when somebody verified the startup steps, or that nobody did
	CleanupModes []cleanupMode
}

// repoRow is a branch of the repository: with an environment, only checked out, or
// neither.
type repoRow struct {
	Name, Ref string // Ref is what Git calls it; Name is for a person
	Place     string // main checkout, .worktrees/x, or no worktree
	Path      string // empty without a worktree
	Main      bool   // the checkout that the others belong to
	Dirty     bool
	Sync      string
	Commit    time.Time
	Env       *branchRow // nil without an environment
	Run       *runRow    // the last one of the environment
	Live      *worktreeLive
	Cleanup   *inventory.CleanupNote
	Last      bool
}

// repoReload is how an edit reaches one app.
type repoReload struct{ Service, Kind, Label, Hint, Note, From string }

type cleanupMode struct{ Value, Text string }

var repoTabs = []string{"branches", "startup", "resources", "configuration"}

// handleRepository serves GET /fragments/repository?name=N[&path=P]&tab=T.
func (s *Server) handleRepository(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	repo, code, problem := s.repoNamed(q.Get("name"), q.Get("path"))
	if repo == nil {
		http.Error(w, problem, code)
		return
	}
	if !slices.Contains(repoTabs, q.Get("tab")) {
		http.Error(w, "tab must be "+strings.Join(repoTabs, ", "), http.StatusBadRequest)
		return
	}
	inv, err := s.cardInventory()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cfg, _ := config.Load()
	p := repositoryPage{Repo: *repo, Plan: s.repoPlan(*repo, cfg), Entry: repoEntry(*repo), Live: s.liveViews([]repos.Repo{*repo}, cfg)[repo.Path],
		Tab: q.Get("tab"), Ready: repo.Readiness == repos.Ready}
	envs := slices.DeleteFunc(slices.Clone(inv.Instances), func(i inventory.Instance) bool { return mainOf(i) != repo.Path })
	views := make([]inventory.View, len(envs))
	for i, e := range envs {
		views[i] = e.View
	}
	p.Chip = repoState(*repo, views)
	switch p.Tab {
	case "branches":
		p.Rows = s.repoRows(*repo, envs, inv.Docker, p.Live)
	case "configuration":
		p.Secrets = s.repoSecrets(*repo)
		p.Reload, p.SetUp = repoSetUp(*repo, envs)
		p.CleanupModes = []cleanupMode{{config.CleanupOff, "do nothing"}, {config.CleanupSuggest, "suggest a cleanup"}, {config.CleanupAuto, "clean up by itself"}}
	}
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "repository-parts", p); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b.Bytes()) //nolint:errcheck // client gone
}

// repoNamed finds a repository of the scan. Two can have the same name, and then only the
// path says which one. Without one the code is 404 or 409, and problem says it in words.
func (s *Server) repoNamed(name, path string) (repo *repos.Repo, code int, problem string) {
	res, _ := s.currentRepos()
	for i := range res.Repos {
		if res.Repos[i].Name != name || name == "" || path != "" && res.Repos[i].Path != path {
			continue
		}
		if repo != nil {
			return nil, http.StatusConflict, fmt.Sprintf("more than one repository is named %q; pass path=", name)
		}
		repo = &res.Repos[i]
	}
	if repo == nil {
		return nil, http.StatusNotFound, fmt.Sprintf("no repository named %q", name)
	}
	return repo, http.StatusOK, ""
}

// repoState says what a repository does, on its page and in the list. What runs or needs a
// look comes first, as in Environments. One that nobody set up says that before it says
// Stopped: no branch of it can start.
func repoState(repo repos.Repo, views []inventory.View) chipView {
	c, counts := chipView{Class: "off", Glyph: glyphOff, Label: "Ready"}, stateCounts(views)
	switch {
	case len(counts) > 0 && counts[0].Class != "off":
		c = counts[0]
		if c.Label = summaryOf(views); len(counts) > 1 { // it names only what comes first
			var all []string
			for _, n := range counts {
				all = append(all, n.Label)
			}
			c.Title = strings.Join(all, ", ")
		}
	case repo.Readiness == repos.Draft:
		c = chipView{Class: "attention", Glyph: glyphAttention, Label: "Setup unverified", Title: repo.ReadinessReason}
	case repo.Readiness != repos.Ready:
		c.Label, c.Title = "Not set up", repo.ReadinessReason
	case len(views) > 0:
		c.Label = summaryOf(views)
	}
	return c
}

// repoRows are the branches in the order of the page: the main checkout, then as in
// Environments, then what has no environment, and the ones without a worktree with the
// newest commit first.
func (s *Server) repoRows(repo repos.Repo, envs []inventory.Instance, docker inventory.DockerStatus, live liveView) []repoRow {
	var rows []repoRow
	trees, branches := slices.Clone(repo.Worktrees), slices.Clone(repo.Branches)
	// The scan is some seconds old. A start that made a worktree since then has an environment.
	branches = slices.DeleteFunc(branches, func(b repos.Branch) bool {
		at := repos.WorktreeDir(repo.Path, b.Name)
		made := slices.ContainsFunc(envs, func(e inventory.Instance) bool {
			return e.Branch == b.Name && e.Root == at && e.State != inventory.StateMissingCheckout
		})
		if made {
			trees = append(trees, repos.Worktree{Path: at, Branch: b.Name, LastCommit: b.LastCommit, Ahead: b.Ahead, Behind: b.Behind, Upstream: b.Upstream})
		}
		return made
	})
	for _, t := range trees {
		row := repoRow{Name: branchLabel(t.Branch), Ref: t.Branch, Place: relPath(repo.Path, t.Path), Path: t.Path, Main: t.Main, Dirty: t.Dirty, Commit: t.LastCommit,
			Sync: syncText(t.Ahead, t.Behind, t.Upstream), Live: live.WorktreeFor(t.Path), Cleanup: live.CleanupNoteFor(t.Path)}
		if i := slices.IndexFunc(envs, func(e inventory.Instance) bool { return e.Root == t.Path && e.Branch == t.Branch }); i >= 0 {
			in := envs[i]
			if dir, _, _, _, err := s.resolveInstance(in.Project); err == nil {
				if last := runs.Latest(dir); last != nil {
					row.Run = &runRow{Run: last}
					// it can have begun after the inventory was read: the row offers it, not a second start
					in.LastRun = inventory.ReadLastRun(dir)
					in.View = s.view(in, docker, time.Now())
				}
			}
			row.Env = &branchRow{Instance: in, Commands: cliCommands(in)}
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b repoRow) int {
		return cmp.Or(trueFirst(a.Main, b.Main), cmp.Compare(a.rank(), b.rank()), cmp.Compare(a.Name, b.Name))
	})
	slices.SortStableFunc(branches, func(a, b repos.Branch) int { return b.LastCommit.Compare(a.LastCommit) })
	for _, b := range branches {
		rows = append(rows, repoRow{Name: b.Name, Ref: b.Name, Place: "no worktree", Commit: b.LastCommit, Sync: syncText(b.Ahead, b.Behind, b.Upstream)})
	}
	if len(rows) > 0 {
		rows[len(rows)-1].Last = true
	}
	return rows
}

func (r repoRow) rank() int {
	if r.Env == nil {
		return 9
	}
	return r.Env.rank()
}

// Node is how the drawing shows the branch. One without an environment is on a dotted line.
func (r repoRow) Node() string {
	if r.Env == nil {
		return "none"
	}
	return r.Env.Node()
}

// Lane is the colour of the branch.
func (r repoRow) Lane() int {
	if r.Env == nil {
		return 0
	}
	return r.Env.Lane
}

// Chip is the state of the environment, and Problem what is wrong with it.
func (r repoRow) Chip() chipView {
	if r.Env == nil {
		return chipView{Class: "off", Glyph: glyphOff, Label: "No environment"}
	}
	return viewChip(r.Env.View)
}

func (r repoRow) Problem() string {
	if r.Env == nil {
		return ""
	}
	return r.Env.View.Problem
}

// Button is the one thing that the row offers first: to start or wake a branch where
// nothing runs, or to follow its run. The rest is on the page of the branch, so there it
// is Show. The zero Action is a start that asks (start.go).
func (r repoRow) Button() inventory.Action {
	if r.Env == nil {
		return inventory.Action{}
	}
	if a := rowAction(&inventory.InstanceRef{View: r.Env.View}); a.ID != "" {
		return a
	}
	return inventory.Action{ID: "show", Label: "Show"}
}

// rowOf and switchOf are what the button and the menu of a row, and a switch of live mode,
// need besides.
type rowOf struct {
	Repo  repos.Repo
	Ready bool
	Row   repoRow
	Key   string
}

func rowIn(repo repos.Repo, ready bool, row repoRow, key string) rowOf {
	return rowOf{repo, ready, row, key}
}

type switchOf struct {
	Live          liveView
	Word, Key, Of string // Of is the repository, where a page has more than one
}

func liveSwitch(v liveView, word, key, of string) switchOf { return switchOf{v, word, key, of} }

// syncText is where a branch is against the one that it tracks.
func syncText(ahead, behind int, upstream string) string {
	switch {
	case upstream == "":
		return "no upstream"
	case ahead == 0 && behind == 0:
		return "up to date"
	case behind == 0:
		return fmt.Sprintf("%d ahead", ahead)
	case ahead == 0:
		return fmt.Sprintf("%d behind", behind)
	}
	return fmt.Sprintf("%d ahead, %d behind", ahead, behind)
}

// N counts the rows of a filter: all, tree or other.
func (p repositoryPage) N(filter string) int {
	n := 0
	for _, r := range p.Rows {
		if filter == "all" || (r.Path != "") == (filter == "tree") {
			n++
		}
	}
	return n
}

// Total is every branch of the repository, for the name of the tab.
func (p repositoryPage) Total() int { return len(p.Worktrees) + len(p.Branches) }

// Folder is where the repository is, without its own name.
func (p repositoryPage) Folder() string { return tildePath(filepath.Dir(p.Path)) }

// Href is the address of one of its tabs.
func (p repositoryPage) Href(tab string) template.URL { return repoHref(p.Name, p.Path, tab) }

// repoAt is the address of the page of the repository with its main checkout there.
func repoAt(root string) template.URL { return repoHref(filepath.Base(root), root, "branches") }

// repoHref is the address of a tab of a repository. The path says which one of two with the
// same name.
func repoHref(name, path, tab string) template.URL {
	at := "#project/" + url.PathEscape(name)
	if tab != "branches" {
		at += "/" + tab
	}
	return template.URL(at + "?path=" + url.QueryEscape(path))
}

// Fetched says when Git last asked the remote for news: it writes FETCH_HEAD then.
func (p repositoryPage) Fetched() string {
	fi, err := os.Stat(filepath.Join(p.Path, ".git", "FETCH_HEAD"))
	if err != nil {
		return "Never fetched"
	}
	return "Fetched " + ago(fi.ModTime())
}

// repoSetUp is how an edit reaches each app, and how far the setup is. The environments
// know what kind of thing a service is.
func repoSetUp(repo repos.Repo, envs []inventory.Instance) (reload []repoReload, setUp string) {
	k, _, err := knowledge.LoadFor(repo.Path, repo.Path)
	if err != nil || k == nil {
		return nil, "nobody recorded them yet"
	}
	kinds := map[string]string{}
	for _, e := range envs {
		for _, svc := range e.Services {
			kinds[envName(svc)] = svc.Logo()
		}
	}
	for _, r := range k.Reload {
		label, hint := knowledge.ReloadText(r.Mode, r.Proposed)
		from := "recorded"
		if r.Proposed {
			from = "found by the scan, not confirmed"
		}
		reload = append(reload, repoReload{Service: r.Service, Kind: cmp.Or(kinds[r.Service], "service"), Label: label, Hint: hint, Note: r.Note, From: from})
	}
	if k.Status != knowledge.StatusVerified || k.Verification == nil {
		return reload, "not verified yet"
	}
	if day, err := time.ParseInLocation(time.DateOnly, k.Verification.Date, time.Local); err == nil {
		return reload, "verified " + dayText(day, time.Now())
	}
	return reload, "verified"
}

// dayText is a day without its hour: today, yesterday or 3 d ago.
func dayText(day, now time.Time) string {
	switch n := int(now.Sub(day).Hours() / 24); {
	case n < 1:
		return "today"
	case n == 1:
		return "yesterday"
	}
	return ago(day)
}
