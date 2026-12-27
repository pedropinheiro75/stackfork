package dashboard

import (
	"bytes"
	"cmp"
	"net/http"
	"slices"
	"strconv"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// Start a branch is one dialog, for every place that offers it: a repository, one of its
// branches that does not run, and how to run it. The server writes it, and start.js knows
// the ids. The click posts the action start, or up for a branch that sleeps.

// startView is the dialog with one repository chosen.
type startView struct {
	Repos   []startRepo
	Repo    repos.Repo
	Ready   bool // stackfork knows how it starts
	Choices []startChoice
	Running int  // branches that need no start
	Silent  bool // Docker does not answer: nothing can start
	NoProxy bool // each address needs the port of its app
}

type startRepo struct {
	Path, Name, Folder string
	Ready, Chosen      bool
}

// startChoice is one branch that can start.
type startChoice struct {
	Name, Note, When string
	Lane             int
	Node             string // as in the list: sleep, off, or none for a branch without a worktree
	Do               string // Start or Wake
	Where            string // what the start creates or uses
	Address          string
	Branch           string // as Git knows it
	Path             string // its checkout, "" without one
	Project          string // the environment that wakes, and nothing starts
	Modes            []string
	Mode             string // the one that it uses without another word
	Sleep            string // after how many idle minutes its environment sleeps, 0 for never, "" without one
}

// startPlan is what the plan of a checkout says about its start. A worktree can have a plan
// of its own.
type startPlan struct {
	Modes    []string
	Mode     string
	Hostname string // the address that it asks for
}

func startPlanOf(checkout, main string, cfg *config.Config) startPlan {
	p := startPlan{Modes: []string{knowledge.ModeContainer}, Mode: knowledge.ModeContainer}
	k, _, err := knowledge.LoadFor(checkout, main)
	if err != nil || k == nil {
		return p
	}
	p.Modes, p.Hostname = nil, k.Plan.PrepareHostname()
	for _, m := range []string{knowledge.ModeContainer, knowledge.ModeHybrid} {
		if k.Plan.SupportsMode(m) {
			p.Modes = append(p.Modes, m)
		}
	}
	if cfg != nil {
		p.Mode, _ = cfg.ModeForPlan(main, k.Plan)
	}
	if len(p.Modes) > 0 && !slices.Contains(p.Modes, p.Mode) {
		p.Mode = p.Modes[0] // the only one that can start
	}
	return p
}

// handleStart serves GET /fragments/start?repo=PATH, or ?last=PATH for a guess: with that
// one gone, or nothing said, it is the first repository that is set up. A guess whose
// branches all run gives way to one that has a branch to start. 204 says that there is no
// repository at all.
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	res, _ := s.currentRepos()
	list := sortRepos(res.Repos)
	if len(list) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	at := func(path string) int {
		return slices.IndexFunc(list, func(r repos.Repo) bool { return r.Path == path })
	}
	pick := at(r.URL.Query().Get("repo"))
	if pick < 0 && r.URL.Query().Get("repo") != "" {
		http.Error(w, "This repository is not in the folders that stackfork scans. Add its folder in Settings.", http.StatusNotFound)
		return
	}
	inv, err := s.collect()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cfg, _ := config.Load()
	guess := pick < 0
	if guess {
		pick = at(r.URL.Query().Get("last"))
	}
	if pick < 0 {
		pick = max(0, slices.IndexFunc(list, func(r repos.Repo) bool { return r.Readiness == repos.Ready }))
	}
	v := startOf(list[pick], inv, cfg)
	if guess && v.Ready && len(v.Choices) == 0 {
		for i, r := range list {
			if r.Readiness != repos.Ready {
				continue
			}
			if other := startOf(r, inv, cfg); len(other.Choices) > 0 {
				pick, v = i, other
				break
			}
		}
	}
	for i, r := range list {
		v.Repos = append(v.Repos, startRepo{Path: r.Path, Name: r.Name, Folder: r.Group, Ready: r.Readiness == repos.Ready, Chosen: i == pick})
	}
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "start", v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b.Bytes()) //nolint:errcheck // client gone
}

// BothModes says that a branch has a choice of its mode.
func (v startView) BothModes() bool {
	return slices.ContainsFunc(v.Choices, func(c startChoice) bool { return len(c.Modes) > 1 })
}

// startOf is the dialog about one repository, without the list of the others.
func startOf(repo repos.Repo, inv inventory.Inventory, cfg *config.Config) startView {
	v := startView{Repo: repo, Ready: repo.Readiness == repos.Ready, Silent: inv.Docker.Silent(), NoProxy: !inv.Proxy.Running}
	tmpl := ""
	if cfg != nil {
		tmpl = cfg.HostnameTemplate()
	}
	// made is the environment that a branch has at a place by now: the scan is some
	// seconds old.
	made := func(root, branch string) (branchRow, bool) {
		i := slices.IndexFunc(inv.Instances, func(i inventory.Instance) bool { return i.Root == root && i.Branch == branch })
		if i < 0 {
			return branchRow{}, false
		}
		return branchRow{Instance: inv.Instances[i]}, true
	}
	// choice is a branch with what its plan and its environment say about a start. The
	// address is the one that prepare gives, as its row says it while the app runs.
	choice := func(name, root, branch string, plan startPlan) (startChoice, branchRow) {
		in, ok := made(root, branch)
		c := startChoice{Name: name, Node: "none", Do: "Start", Modes: plan.Modes, Mode: plan.Mode}
		if ok {
			c.Lane, c.Node, c.Sleep = in.Lane, in.Node(), strconv.Itoa(in.IdleMinutes)
			plan.Hostname = "" // a second prepare has what the first one recorded, not the plan
		}
		project, _ := identity.ProjectName(root, branch) //nolint:errcheck // only an unnamed environment needs it
		host, _, err := identity.Naming{Asked: plan.Hostname, Saved: in.Hostname, Template: tmpl, Main: repo.Path, Root: root, Branch: branch, Project: project,
			Taken: func(h string) bool {
				return slices.ContainsFunc(inv.Instances, func(i inventory.Instance) bool { return i.Hostname == h })
			}}.Hostname()
		if err == nil {
			c.Address = host
			if !v.NoProxy {
				c.Address = bareURL(knowledge.ProxyURL(host, false, inv.Proxy.Port))
			}
		}
		return c, in
	}

	main := startPlanOf(repo.Path, repo.Path, cfg) // also of a worktree that is not there yet
	branches := slices.Clone(repo.Branches)
	slices.SortStableFunc(branches, func(a, b repos.Branch) int { return b.LastCommit.Compare(a.LastCommit) })
	for _, b := range branches {
		dir := repos.WorktreeDir(repo.Path, b.Name)
		c, _ := choice(b.Name, dir, b.Name, main)
		if c.Node == "on" {
			v.Running++
			continue
		}
		c.Node, c.Lane = "none", 0 // an environment that lost its folder is not on the page
		c.Note, c.When, c.Where, c.Branch = "not checked out", ago(b.LastCommit), "Creates "+relPath(repo.Path, dir), b.Name
		v.Choices = append(v.Choices, c)
	}
	var trees []startChoice
	for _, t := range repo.Worktrees {
		c, in := choice(branchLabel(t.Branch), t.Path, t.Branch, startPlanOf(t.Path, repo.Path, cfg))
		c.Note, c.When, c.Where, c.Branch, c.Path = "checked out", ago(t.LastCommit), "Uses "+relPath(repo.Path, t.Path), t.Branch, t.Path
		if t.Path == repo.Path {
			c.Where = "Uses the main checkout"
		}
		switch {
		case c.Node == "none":
		case in.View.State == inventory.StateStopped:
			c.Note = "stopped"
		case in.View.State == inventory.ViewSleeping: // it has an address that answers already
			c.Note, c.When, c.Do, c.Address, c.Path, c.Project = "sleeping", "wakes instead", "Wake", in.Address().Text, "", in.Project
		default:
			v.Running++
			continue
		}
		trees = append(trees, c)
	}
	slices.SortStableFunc(trees, func(a, b startChoice) int {
		return cmp.Or(cmp.Compare(startPlace(a), startPlace(b)), cmp.Compare(a.Name, b.Name))
	})
	v.Choices = append(v.Choices, trees...)
	return v
}

// startPlace puts a checkout that never started before one that stopped, and what sleeps
// at the end.
func startPlace(c startChoice) int {
	return slices.Index([]string{"none", "off", "sleep"}, c.Node)
}
