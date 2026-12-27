package dashboard

import (
	"bytes"
	"net/http"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// Repositories has a row for each repository that the scan found, with the way to its page.
// As in the other lists the server writes the parts for every poll (GET /fragments/repos).
// repositories.js narrows and sorts the rows.

// repositoryList is the view.
type repositoryList struct {
	Configured bool       // somebody chose the folders
	Likely     string     // before that, a folder that can be the one (likelyFolder)
	Looking    folderList // the ones that are set now, while the first look in them is on its way
	Scanning   bool       // a person asked for a scan, and it did not end yet
	Live       bool       // one of them can have live mode
	Rows       []listedRepo
}

// listedRepo is one of its rows.
type listedRepo struct {
	repos.Repo
	At     int      // its place when what runs comes first
	Chip   chipView // the state on its page
	Up     bool     // something of it runs
	Live   liveView
	First  bool   // of the ones that nobody set up: a view has one filled button
	Search string // its name and its folder, in small letters
}

func (s *Server) handleReposFragment(w http.ResponseWriter, r *http.Request) {
	scanning := s.rescanning() // before the rows: when that scan ended, they are from it or newer
	res, _ := s.currentRepos()
	inv, err := s.cardInventory()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	cfg, _ := config.Load()
	rows := listedRepos(res.Repos, inv.Instances, s.liveViews(res.Repos, cfg))
	list := repositoryList{Configured: res.Configured, Scanning: scanning, Live: slices.ContainsFunc(rows, listedRepo.HasLive), Rows: rows}
	if len(rows) == 0 && cfg != nil {
		if roots := cfg.ResolvedRoots(); !isAbout(res, roots) {
			list.Looking = foldersAt(roots)
		} else if !list.Configured {
			list.Likely = likelyFolder(cfg)
		}
	}
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "repositories-parts", list); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b.Bytes()) //nolint:errcheck // client gone
}

func listedRepos(all []repos.Repo, insts []inventory.Instance, lives map[string]liveView) []listedRepo {
	views, up := map[string][]inventory.View{}, map[string]int{}
	for _, in := range insts {
		views[mainOf(in)] = append(views[mainOf(in)], in.View)
		if in.View.Live {
			up[mainOf(in)]++
		}
	}
	all = slices.Clone(all)
	for i := range all {
		all[i].Running = up[all[i].Path] // now, and not when the scan looked
	}
	var rows []listedRepo
	first := true
	for i, repo := range sortRepos(all) {
		row := listedRepo{Repo: repo, At: i, Live: lives[repo.Path], Chip: repoState(repo, views[repo.Path]), Up: repo.Running > 0}
		if !row.Ready() {
			row.First, first = first, false
		}
		row.Search = strings.ToLower(repo.Name + " " + row.Folder())
		rows = append(rows, row)
	}
	return rows
}

// Ready says that stackfork knows how it starts.
func (r listedRepo) Ready() bool { return r.Readiness == repos.Ready }

// Folder is where it is, without its own name.
func (r listedRepo) Folder() string { return tildePath(filepath.Dir(r.Path)) }

// BranchNames are its branches, one on each line: a search looks in them too, and the row
// then says which one it found.
func (r listedRepo) BranchNames() string {
	var names []string
	for _, t := range r.Worktrees {
		names = append(names, branchLabel(t.Branch))
	}
	for _, b := range r.Branches {
		names = append(names, b.Name)
	}
	return strings.Join(names, "\n")
}

// HasLive says that live mode is on, or that somebody can turn it on: there is nothing to
// update before the set up began.
func (r listedRepo) HasLive() bool {
	return r.Live.Show && (r.Live.Enabled || r.Ready() || r.Readiness == repos.Draft)
}

// In says that a filter shows it.
func (r listedRepo) In(filter string) bool {
	switch filter {
	case "running":
		return r.Up
	case "live":
		return r.Live.Enabled
	case "setup":
		return !r.Ready()
	}
	return true
}

// Filters are the names of the filters that show it.
func (r listedRepo) Filters() string {
	var in []string
	for _, f := range repositoryFilters {
		if r.In(f.Key) {
			in = append(in, f.Key)
		}
	}
	return strings.Join(in, " ")
}

var repositoryFilters = []filterPill{
	{Key: "all", Label: "All"},
	{Key: "running", Label: "Running", Dot: "ok"},
	{Key: "live", Label: "Live", Dot: "live"},
	{Key: "setup", Label: "Not set up", Dot: "stopped"},
}

// Pills are the filters that show something.
func (l repositoryList) Pills() []filterPill {
	var out []filterPill
	for _, f := range repositoryFilters {
		for _, r := range l.Rows {
			if r.In(f.Key) {
				f.N++
			}
		}
		if f.N > 0 {
			out = append(out, f)
		}
	}
	return out
}
