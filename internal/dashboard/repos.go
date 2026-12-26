package dashboard

import (
	"bytes"
	"cmp"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

//go:embed templates/repos.html.tmpl templates/cleanup.html.tmpl
var reposTemplateSrc embed.FS

var reposFuncs = template.FuncMap{
	// projectHref is the Project page link: the name as a path segment and the
	// checkout path as a query value, so same-named repos stay apart.
	"projectHref": func(name, path string) template.URL {
		return template.URL("#project/" + url.PathEscape(name) + "?path=" + url.QueryEscape(path))
	},
	"entryCommand": entryCommand,
	"date": func(t time.Time) string {
		if t.IsZero() {
			return "-"
		}
		return t.Format("2006-01-02")
	},
	// shq single-quotes a value for the copyable shell commands.
	"shq":        shq,
	"prompt":     repos.Prompt,
	"worktreeAt": repos.WorktreeDir,
	"rowAction":  rowAction,

	"relPath":         relPath,
	"tilde":           tildePath,
	"ago":             ago,
	"stamp":           stamp,
	"repoChip":        repoChip,
	"rowChip":         rowChip,
	"aheadBehindText": aheadBehindText,
	"bar":             bar,
	"detached":        func(branch string) bool { return strings.HasPrefix(branch, "detached-") },
	"shortSha":        shortSha,
	"isLast":          func(i, n int) bool { return i == n-1 },
	"unixSec":         func(t time.Time) int64 { return t.Unix() },
	"folder":          func(r repos.Repo) string { return r.Group },
	"firstSetup":      firstSetup,
}

// relPath is a worktree's path as the Repos table shows it: the main checkout
// says so, a path inside the repo is relative to it (.worktrees/x), anything
// else is absolute with the home folder written as ~.
func relPath(repo, path string) string {
	if path == repo {
		return "main checkout"
	}
	if rel, err := filepath.Rel(repo, path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return tildePath(path)
}

func tildePath(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if p == home {
			return "~"
		}
		if strings.HasPrefix(p, home+string(filepath.Separator)) {
			return "~" + filepath.ToSlash(p[len(home):])
		}
	}
	return p
}

// ago is the relative LAST ACTIVITY text ("5 min ago", "3 w ago"); the zero
// time is an em dash.
func ago(t time.Time) string {
	if t.IsZero() {
		return "\u2014"
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	case d < 7*24*time.Hour:
		return fmt.Sprintf("%d d ago", int(d.Hours()/24))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%d w ago", int(d.Hours()/(24*7)))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%d mo ago", int(d.Hours()/(24*30)))
	}
	return fmt.Sprintf("%d y ago", int(d.Hours()/(24*365)))
}

// stamp is the full timestamp for a title attribute.
func stamp(t time.Time) string {
	if t.IsZero() {
		return "no commits"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// repoChip is the STATUS column. What its branches do beats everything; a
// repo that is not set up says so before it says Sleeping or Stopped, because
// Start is refused for it. The title counts every state when there are more.
func repoChip(r repos.Repo) chipView {
	var views []inventory.View
	for _, w := range r.Worktrees {
		if w.Instance != nil {
			views = append(views, w.Instance.View)
		}
	}
	counts := stateCounts(views)
	switch {
	case len(counts) > 0 && counts[0].Class != "off":
		c := counts[0]
		if len(counts) > 1 {
			var all []string
			for _, n := range counts {
				all = append(all, n.Label)
			}
			c.Title = strings.Join(all, ", ")
		}
		return c
	case r.Readiness == repos.NeedsLearn || r.Readiness == repos.Unknown:
		return chipView{Class: "off", Glyph: glyphOff, Label: "Not set up"}
	case r.Readiness == repos.Draft:
		return chipView{Class: "attention", Glyph: glyphBusy, Label: "Setup unverified"}
	case len(counts) > 0:
		return counts[0]
	case len(views) > 0:
		return chipView{Class: "off", Glyph: glyphOff, Label: "Stopped"}
	}
	return chipView{Class: "ok", Glyph: "\u2713", Label: "Ready"}
}

// rowAction is what a worktree's row offers instead of Show environment: to
// start or wake a branch where nothing runs, or to follow its run. The zero
// Action means that Environments has the rest.
func rowAction(ref *inventory.InstanceRef) inventory.Action {
	if ref == nil {
		return inventory.Action{ID: inventory.ActUp, Label: "Start"}
	}
	if len(ref.View.Actions) > 0 {
		a := ref.View.Actions[0]
		if a.ID == inventory.ActRun || !ref.View.Live && (a.ID == inventory.ActUp || a.ID == inventory.ActWake) {
			return a
		}
	}
	return inventory.Action{}
}

// aheadBehindText is the screen-reader / title text of the AheadBehindBar.
// The counts are against the branch's upstream, never against main.
func aheadBehindText(ahead, behind int, upstream string) string {
	switch {
	case upstream == "":
		return "no upstream"
	case ahead == 0 && behind == 0:
		return "up to date"
	}
	return fmt.Sprintf("%d ahead, %d behind upstream", ahead, behind)
}

// barView is the two segment widths (px) of the 56 px AheadBehindBar.
type barView struct{ Ahead, Behind int }

// bar splits 56 px in proportion to ahead / (ahead + behind), with a 4 px
// minimum for a non-zero side.
func bar(ahead, behind int) barView {
	const total, min = 56, 4
	switch {
	case ahead <= 0 && behind <= 0:
		return barView{}
	case behind <= 0:
		return barView{Ahead: total}
	case ahead <= 0:
		return barView{Behind: total}
	}
	a := total * ahead / (ahead + behind)
	if a < min {
		a = min
	}
	if a > total-min {
		a = total - min
	}
	return barView{Ahead: a, Behind: total - a}
}

// detachedAt is the name of a checkout on a commit and on no branch: detached-SHA. A branch
// can have a name that begins like that.
var detachedAt = regexp.MustCompile(`^detached-([0-9a-f]{7})[0-9a-f]*$`)

// branchLabel is a branch as a person reads it.
func branchLabel(branch string) string {
	if m := detachedAt.FindStringSubmatch(branch); m != nil {
		return "detached @ " + m[1]
	}
	return branch
}

func shortSha(branch string) string {
	sha := strings.TrimPrefix(branch, "detached-")
	if len(sha) > 7 {
		sha = sha[:7]
	}
	return sha
}

// sortRepos orders the table: repos with a running or partial instance first,
// then most recent activity, then name. The input is left as it is.
func sortRepos(in []repos.Repo) []repos.Repo {
	out := append([]repos.Repo(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Running > 0) != (b.Running > 0) {
			return a.Running > 0
		}
		if !a.LastCommit.Equal(b.LastCommit) {
			return a.LastCommit.After(b.LastCommit)
		}
		return a.Name < b.Name
	})
	return out
}

// firstSetup is the path of the first repo (in table order) that is not set
// up: the one row that gets the view's filled "Set up" button.
func firstSetup(rs []repoView) string {
	for _, r := range rs {
		if r.Readiness != repos.Ready {
			return r.Path
		}
	}
	return ""
}

var reposTemplate = template.Must(
	template.New("repos.html.tmpl").Funcs(reposFuncs).ParseFS(reposTemplateSrc, "templates/repos.html.tmpl", "templates/cleanup.html.tmpl"))

// StartFunc starts the instance of one checkout, writing progress lines to
// out. The CLI supplies it (cli.StartEnv), so the page and the command run
// the same code and the dashboard never imports the CLI.
type StartFunc func(out, errOut io.Writer, r StartRequest) error

// StartRequest is what a start from the page is about.
type StartRequest struct {
	Checkout string
	// Branch is the one that the page means, of the repository with its main checkout at
	// Repo ("" when the page did not say). A checkout can be on another one by the time that
	// the start looks, or be no checkout any more: then nothing starts.
	Branch  string
	Repo    string
	Mode    string // container, hybrid, or "" for the one of the repository
	Trigger string // the label that the run records, always TriggerDashboard here
	// Observer receives the changes of the run for the stream (nil: none wanted).
	Observer func(runs.Event)
}

// ResetFunc throws away the environment of one checkout and starts it from zero
// (cli.StartEnv with Reset). approved is what the person agreed to: the run refuses when
// the checkout is another environment by then, when the recipe of main changed, and when
// more volumes would go. It goes on with the code as it is when approved says that it
// cannot be updated.
type ResetFunc func(out, errOut io.Writer, approved lifecycle.ResetPreview, obs func(runs.Event)) error

// ResetPreviewFunc is what a reset would do (cli.PreviewReset). With sync it asks the
// upstream if the code can be updated: that takes some seconds.
type ResetPreviewFunc func(ctx context.Context, checkout string, fromMain, sync bool) (lifecycle.ResetPreview, error)

// TriggerDashboard is the trigger of every run the dashboard starts, directly
// or through the commands of /api/run (STACKFORK_TRIGGER).
const TriggerDashboard = "dashboard"

// DeriveFunc is the plan a Start of one checkout would run (cli.DerivePlan).
// insts is the scan's inventory, so the call reads no Docker state of its own.
type DeriveFunc func(checkout string, insts []inventory.Instance) (lifecycle.DerivedPlan, error)

// derivedEntry is one cached DeriveFunc result.
type derivedEntry struct {
	plan lifecycle.DerivedPlan
	err  error
}

// reposState is the in-memory scan the page and the actions work from.
type reposState struct {
	mu       sync.Mutex
	res      *repos.Result
	at       time.Time
	scanning bool
	bg       sync.WaitGroup // background scans in flight
	// asked counts the actions that can have changed a repository, and seen is how many of
	// them res knows. While they differ, a request waits for the scan (currentRepos).
	asked, seen int
	full        bool // the next scan also looks for new repositories
	insts       []inventory.Instance
	// derived caches DerivePlan per repo path. It is dropped when a scan
	// replaces res and when somebody asks for one (rescan).
	// ponytail: a cache cleared by events, not file watching; add a mtime key on
	// knowledge.json and the manifest if a stale list shows up.
	derived map[string]derivedEntry
}

// Wait blocks until background scans have finished (tests use it so a scan
// never outlives its temp directories).
func (s *Server) Wait() { s.repos.bg.Wait() }

// goScan begins a scan. Its caller holds the lock and saw that none is on its way: with two
// of them the older one could end later, and take the place of the newer one.
func (s *Server) goScan() {
	s.repos.scanning = true
	s.repos.bg.Add(1)
	go func() {
		defer s.repos.bg.Done()
		s.scan()
	}()
}

func (s *Server) rescanAfter() time.Duration {
	if s.RescanAfter > 0 {
		return s.RescanAfter
	}
	return rescanAfter
}

// rescanAfter is how old the in-memory scan may get before a request kicks
// off a background refresh (git data is cached, so a refresh is cheap).
const rescanAfter = 5 * time.Second

// scanWait is how long a request waits for the scan after an action.
const scanWait = 2 * time.Second

func (s *Server) scan() {
	s.repos.mu.Lock()
	asked, full := s.repos.asked, s.repos.full
	s.repos.full = false
	s.repos.mu.Unlock()
	cfg, err := config.Load()
	if err != nil {
		cfg = &config.Config{}
	}
	var insts []inventory.Instance
	if len(cfg.Roots) > 0 {
		if inv, err := s.collect(); err == nil {
			insts = inv.Instances
		}
	}
	res := repos.Scan(repos.Options{
		Config: cfg, Instances: insts, ProfileDirs: s.ProfileDirs,
		CacheFile: filepath.Join(s.NewStateBase, "repos-cache.json"), Rescan: full,
	})
	s.scanned(res, insts, asked)
}

// scanned keeps a scan. asked is how many actions had ended when it began: one that ended
// since then is not in it, so another scan follows.
func (s *Server) scanned(res repos.Result, insts []inventory.Instance, asked int) {
	s.repos.mu.Lock()
	defer s.repos.mu.Unlock()
	s.repos.res, s.repos.at, s.repos.seen = &res, time.Now(), asked
	s.repos.insts, s.repos.derived = insts, nil
	s.repos.scanning = false
	if asked != s.repos.asked || s.repos.full {
		s.goScan()
	}
}

// currentRepos returns the last scan at once and refreshes it in the
// background when it is old. The first calls have to wait for one. After an
// action the last scan is wrong, and the call waits for the next one, but not
// for ever.
func (s *Server) currentRepos() (res repos.Result, scanning bool) {
	s.repos.mu.Lock()
	if !s.repos.scanning && time.Since(s.repos.at) > s.rescanAfter() {
		s.goScan()
	}
	for end := time.Now().Add(scanWait); s.repos.res == nil || s.repos.seen != s.repos.asked && time.Now().Before(end); {
		s.repos.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		s.repos.mu.Lock()
	}
	res, scanning = *s.repos.res, s.repos.scanning
	s.repos.mu.Unlock()
	return s.withDoing(res), scanning
}

// withDoing says in the last scan what the dashboard does to a branch since then. The run
// of a reset says more, once a scan has it.
func (s *Server) withDoing(res repos.Result) repos.Result {
	res.Repos = slices.Clone(res.Repos) // every request shares the ones of the scan
	for i := range res.Repos {
		trees := slices.Clone(res.Repos[i].Worktrees)
		for j := range trees {
			if trees[j].Instance == nil || trees[j].Instance.View.State == inventory.ViewStarting {
				continue
			}
			if word, ok := s.doing.Load(trees[j].Instance.Project); ok {
				in := *trees[j].Instance
				in.View = inventory.Decide(inventory.Instance{State: in.State}, inventory.Facts{Docker: inventory.DockerStatus{Reachable: true}, Doing: word.(string)})
				trees[j].Instance = &in
			}
		}
		res.Repos[i].Worktrees = trees
	}
	return res
}

// rescanAsync forces a refresh now, after a change of the settings.
func (s *Server) rescanAsync(full bool) { s.rescan(full, 0) }

// acted is for the end of an action, or a change of the folders. It can have changed what
// the scan reads, so the next request waits for a new one.
func (s *Server) acted() { s.rescan(false, 1) }

func (s *Server) rescan(full bool, actions int) {
	s.repos.mu.Lock()
	defer s.repos.mu.Unlock()
	s.repos.derived = nil // both can have changed what a Start runs
	s.repos.full = s.repos.full || full
	s.repos.asked += actions
	if !s.repos.scanning {
		s.goScan()
	}
}

func (s *Server) handleRepos(w http.ResponseWriter, r *http.Request) {
	res, scanning := s.currentRepos()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Stackfork-Scanning", strconv.FormatBool(scanning))
	cfg, _ := config.Load()
	w.Write(s.reposJSON(res, cfg)) //nolint:errcheck // client gone
}

type repoView struct {
	repos.Repo
	Search  string
	Plan    *planView
	Entry   *entryView
	Secrets []secretView
	Live    liveView
}

type reposPage struct {
	repos.Result
	Rows       []repoView
	FirstSetup string
	Scanning   bool
	// CleanupModes are the options of the cleanup selector.
	CleanupModes []string
}

func (s *Server) handleReposFragment(w http.ResponseWriter, r *http.Request) {
	res, scanning := s.currentRepos()
	page := reposPage{Result: res, Scanning: scanning, CleanupModes: []string{config.CleanupOff, config.CleanupSuggest, config.CleanupAuto}}
	cfg, _ := config.Load()
	lives := s.liveViews(res.Repos, cfg)
	for _, repo := range sortRepos(res.Repos) {
		var b strings.Builder
		b.WriteString(repo.Group + " " + repo.Name)
		for _, br := range repo.Branches {
			b.WriteString(" " + br.Name)
		}
		for _, w := range repo.Worktrees {
			b.WriteString(" " + w.Branch)
		}
		page.Rows = append(page.Rows, repoView{Repo: repo, Search: strings.ToLower(b.String()), Plan: s.repoPlan(repo, cfg), Entry: repoEntry(repo), Secrets: s.repoSecrets(repo, cfg), Live: lives[repo.Path]})
	}
	page.FirstSetup = firstSetup(page.Rows)
	s.renderFragment(w, "repos", page)
}

func (s *Server) handleSettingsFragment(w http.ResponseWriter, r *http.Request) {
	res, _ := s.currentRepos()
	path, _ := config.Path()
	cfg, err := config.Load()
	if err != nil {
		cfg = &config.Config{}
	}
	s.renderFragment(w, "settings", struct {
		Roots      []repos.RootInfo
		Exclude    []string
		MaxDepth   int
		ConfigPath string
		Secrets    []mappingView
		Resume     bool
		Addresses  []addressOption
	}{foldersOf(cfg, res), cfg.Exclude, cfg.Depth(), path, s.secretMappings(cfg), cfg.ResumeEnabled(), addressOptions(cfg)})
}

// foldersOf are the folders that somebody chose, with how many repositories the last scan
// found in each: -1 for one where it did not look yet.
func foldersOf(cfg *config.Config, res repos.Result) []repos.RootInfo {
	var out []repos.RootInfo
	for _, root := range cfg.ResolvedRoots() {
		f := repos.RootInfo{Path: root, Repos: -1}
		if i := slices.IndexFunc(res.Roots, func(r repos.RootInfo) bool { return r.Path == root }); i >= 0 {
			f = res.Roots[i]
		}
		out = append(out, f)
	}
	return out
}

// addressOption is one entry of the Settings "Addresses" select.
type addressOption struct {
	Value, Text string
	Selected    bool
}

// addressPresets are the address patterns the Settings select offers, in
// order; the first is the default.
var addressPresets = []struct{ Template, Label string }{
	{identity.DefaultHostnameTemplate, "App and worktree (default)"},
	{"{app}-{worktree}-{hash}", "App and worktree, with a random suffix"},
	{"stackfork-{app}-{worktree}", "With a stackfork prefix"},
	{"{worktree}", "Worktree only"},
	{"{worktree}-{hash}", "Worktree with a random suffix (the format used before this setting)"},
}

// addressOptions lists the presets with an example each, rendered for the
// worktree feature-invoices of acme-web. A template in config.json that is
// not a preset is added as a selected last option.
func addressOptions(cfg *config.Config) []addressOption {
	cur := identity.DefaultHostnameTemplate
	if cfg != nil {
		cur = cfg.HostnameTemplate()
	}
	example := func(t string) string {
		return identity.RenderHostname(t, "acme-web", "feature-invoices", "977bbb347841")
	}
	var out []addressOption
	found := false
	for _, p := range addressPresets {
		found = found || p.Template == cur
		out = append(out, addressOption{p.Template, p.Label + ": " + example(p.Template), p.Template == cur})
	}
	if !found {
		out = append(out, addressOption{cur, cur + ": " + example(cur), true})
	}
	return out
}

func (s *Server) renderFragment(w http.ResponseWriter, name string, data interface{}) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := reposTemplate.ExecuteTemplate(w, name, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// --- POST /api/config ------------------------------------------------------

type configRequest struct {
	Op    string `json:"op"`
	Value string `json:"value"`
}

// handleConfig edits the config file with the same code the CLI uses
// (design.md D7a). Root validation happens in config.AddRoot.
func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	if !s.tokenValid(r) {
		http.Error(w, "missing or invalid token", http.StatusForbidden)
		return
	}
	if !s.originAllowed(r.Header.Get("Origin")) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	var req configRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	s.configMu.Lock()
	defer s.configMu.Unlock()
	cfg, err := config.Load()
	if err != nil {
		writeActionResult(w, http.StatusInternalServerError, actionResponse{Message: err.Error()})
		return
	}
	msg := "saved"
	switch req.Op {
	case "add-root":
		var p string
		if p, err = cfg.AddRoot(req.Value); err == nil {
			msg = "added " + p
		}
	case "remove-root":
		err = cfg.RemoveRoot(req.Value)
	case "add-exclude":
		err = cfg.AddExclude(req.Value)
	case "remove-exclude":
		err = cfg.RemoveExclude(req.Value)
	case "set-max-depth":
		n, convErr := strconv.Atoi(strings.TrimSpace(req.Value))
		if convErr != nil {
			err = fmt.Errorf("max depth must be a number")
		} else {
			err = cfg.SetMaxDepth(n)
		}
	case "set-resume-on-start":
		err = cfg.SetResumeOnStart(req.Value)
	case "set-hostname":
		err = cfg.SetHostname(req.Value)
	case "set-mode":
		// value is REPO=MODE; REPO must be a repo found by the scan
		i := strings.LastIndex(req.Value, "=")
		if i < 0 {
			err = errors.New("expected REPO=MODE")
			break
		}
		repo, mode := req.Value[:i], req.Value[i+1:]
		if s.scannedRepo(repo) == nil {
			writeActionResult(w, http.StatusForbidden, actionResponse{Message: "not a repo found by the scan under a configured folder"})
			return
		}
		if k, _, kerr := knowledge.LoadFor(repo, repo); kerr == nil && k != nil && !k.Plan.SupportsMode(mode) && (mode == knowledge.ModeContainer || mode == knowledge.ModeHybrid) {
			var sup []string
			for _, m := range []string{knowledge.ModeContainer, knowledge.ModeHybrid} {
				if k.Plan.SupportsMode(m) {
					sup = append(sup, m)
				}
			}
			err = fmt.Errorf("mode %s is not supported by this plan; supported: %s", mode, strings.Join(sup, ", "))
			break
		}
		err = cfg.SetRepoMode(repo, mode)
	case "rescan":
		s.rescanAsync(true)
		writeActionResult(w, http.StatusOK, actionResponse{OK: true, Message: "rescan started"})
		return
	default:
		http.Error(w, "unknown op", http.StatusBadRequest)
		return
	}
	if err == nil {
		err = cfg.Save()
	}
	if err != nil {
		writeActionResult(w, http.StatusBadRequest, actionResponse{Message: err.Error()})
		return
	}
	switch req.Op {
	case "add-root", "remove-root", "add-exclude", "remove-exclude", "set-max-depth":
		s.acted() // other folders, other repositories: the next look waits for them
	default:
		s.rescanAsync(false)
	}
	writeActionResult(w, http.StatusOK, actionResponse{OK: true, Message: msg})
}

// --- repo actions (start, worktree-add, fetch) ------------------------------

var repoActions = map[string]bool{"start": true, "reset": true, "worktree-add": true, "fetch": true}

// inConfiguredRoots re-checks, at action time, that the path is still under
// a configured root (a root may have been removed since the scan).
func inConfiguredRoots(path string) bool {
	cfg, err := config.Load()
	if err != nil {
		return false
	}
	for _, root := range cfg.ResolvedRoots() {
		if config.Inside(root, path) {
			return true
		}
	}
	return false
}

// handleRepoAction runs after the token and Origin checks. Everything the
// request names must come from the current scan (design.md D8): the repo by
// path, a worktree by path, a branch from that repo's branch list.
func (s *Server) handleRepoAction(w http.ResponseWriter, req actionRequest) {
	res, _ := s.currentRepos()
	var repo *repos.Repo
	for i := range res.Repos {
		if res.Repos[i].Path == req.Repo {
			repo = &res.Repos[i]
		}
	}
	if repo == nil || !inConfiguredRoots(repo.Path) {
		writeActionResult(w, http.StatusForbidden, actionResponse{Message: "not a repo found by the scan under a configured folder"})
		return
	}

	if req.FromMain && req.Action != "reset" {
		writeActionResult(w, http.StatusBadRequest, actionResponse{Message: "from_main applies to reset only"})
		return
	}

	// What does the request act on?
	var checkout, branch string
	if req.Action != "fetch" {
		if req.Path != "" {
			for _, wt := range repo.Worktrees {
				if wt.Path == req.Path { // the one that the page shows: by now it can be on another branch
					checkout, branch = wt.Path, cmp.Or(req.Branch, wt.Branch)
				}
			}
			if checkout == "" || (req.Action != "start" && req.Action != "reset") {
				writeActionResult(w, http.StatusForbidden, actionResponse{Message: "not a worktree of this repo"})
				return
			}
		} else {
			if err := repos.ValidBranch(req.Branch); err != nil {
				writeActionResult(w, http.StatusBadRequest, actionResponse{Message: err.Error()})
				return
			}
			// The page has it without a worktree. For a start it can have one by now, from a
			// start that failed or from a person, but the scan must know the branch.
			known := slices.ContainsFunc(repo.Branches, func(b repos.Branch) bool { return b.Name == req.Branch })
			if req.Action == "start" {
				known = known || slices.ContainsFunc(repo.Worktrees, func(t repos.Worktree) bool { return t.Branch == req.Branch })
				if at, gone := repos.CheckedOutAt(repo.Path, req.Branch); !gone {
					checkout = at
				}
			}
			if !known {
				writeActionResult(w, http.StatusForbidden, actionResponse{Message: "not a branch without a worktree in this repo"})
				return
			}
			branch = req.Branch
		}
		if req.Mode != "" && !s.canRunIn(repo, checkout, req) {
			writeActionResult(w, http.StatusBadRequest, actionResponse{Message: "the plan of " + repo.Name + " has no mode " + req.Mode})
			return
		}
		if req.Action == "start" && repo.Readiness != repos.Ready {
			writeActionResult(w, http.StatusConflict, actionResponse{Message: fmt.Sprintf("%s is %s: %s. Use \"Learn with your agent\" instead", repo.Name, repo.Readiness, repo.ReadinessReason)})
			return
		}
		if req.Action == "start" && s.StartEnv == nil {
			writeActionResult(w, http.StatusServiceUnavailable, actionResponse{Message: "start is not available in this build"})
			return
		}
		if req.Action == "reset" && (s.ResetEnv == nil || s.ResetPreview == nil || checkout == "") {
			writeActionResult(w, http.StatusServiceUnavailable, actionResponse{Message: "reset is not available in this build"})
			return
		}
	}

	lockKey := repo.Path
	if checkout != "" {
		if p, _, err := lifecycle.CheckoutInstance(checkout, branch, s.NewStateBase, s.LegacyStateBase); err == nil {
			lockKey = p
		}
	}
	if !s.tryLockProject(lockKey) {
		writeActionResult(w, http.StatusConflict, actionResponse{Message: stillRunning})
		return
	}
	defer func() { s.unlockProject(lockKey) }() // streamStart takes another one
	defer s.acted()

	switch req.Action {
	case "fetch":
		out, err := repos.Fetch(repo.Path)
		if err != nil {
			writeActionResult(w, http.StatusOK, actionResponse{Message: "fetch failed: " + lastLine(out, err)})
			return
		}
		writeActionResult(w, http.StatusOK, actionResponse{OK: true, Message: "fetched " + repo.Name})
	case "worktree-add":
		wt, err := repos.AddWorktree(repo.Path, branch, "")
		if err != nil {
			writeActionResult(w, http.StatusOK, actionResponse{Message: err.Error()})
			return
		}
		writeActionResult(w, http.StatusOK, actionResponse{OK: true, Message: "created " + wt.Path + copiedNote(wt)})
	case "start":
		s.streamStart(w, repo, checkout, branch, req, &lockKey)
	case "reset":
		s.streamReset(w, repo, checkout, cmp.Or(req.Project, lockKey), req.FromMain)
	}
}

// canRunIn says that the plan of a checkout has the mode that a start asks for.
func (s *Server) canRunIn(repo *repos.Repo, checkout string, req actionRequest) bool {
	k, _, err := knowledge.LoadFor(cmp.Or(checkout, repo.Path), repo.Path)
	if err != nil || req.Action != "start" {
		return false
	}
	return k != nil && k.Plan.SupportsMode(req.Mode) || k == nil && req.Mode == knowledge.ModeContainer
}

func copiedNote(wt repos.WorktreeResult) string {
	if len(wt.Copied) == 0 {
		return ""
	}
	return " (copied " + strings.Join(wt.Copied, ", ") + ")"
}

func lastLine(out string, err error) string {
	if out = strings.TrimSpace(out); out != "" {
		lines := strings.Split(out, "\n")
		return lines[len(lines)-1]
	}
	return err.Error()
}

// stream starts a newline-delimited JSON answer: {"line": "..."} for each
// progress line, then (from finish) one {"ok": bool, "message": "..."}.
func stream(w http.ResponseWriter, okMessage string) (*lineWriter, func(error)) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	lw := &lineWriter{w: w}
	return lw, func(err error) {
		lw.flushPartial()
		resp := actionResponse{OK: err == nil, Message: okMessage + lw.note, Cancelled: errors.As(err, new(cancelled))}
		resp.Run, resp.FailedStep = lw.runInfo()
		if err != nil {
			resp.Message = err.Error()
		}
		b, _ := json.Marshal(resp)
		w.Write(append(b, '\n')) //nolint:errcheck // client gone
		flush(w)
	}
}

// cancelled is the error of a person who did not agree, or did not answer in time. It
// says what that left alone.
type cancelled string

func (c cancelled) Error() string { return "cancelled; " + string(c) }

// confirm asks with the native dialog. left is what stays as it is without a yes.
func confirm(text, left string) error {
	approved, err := Confirm("stackfork", text)
	if err == nil && !approved {
		err = cancelled(left)
	}
	return err
}

// approveHostSteps asks for the plan's host and prepare steps nobody approved
// on this machine, before anything is created or run (design.md D9). verb is
// the dialog's first word (Start, Reset), and mode "" the one of the repository.
func (s *Server) approveHostSteps(lw io.Writer, repo *repos.Repo, checkout, mode, verb string) error {
	// Same lookup as StartEnv: the checkout's own knowledge.json, then the main repo's.
	k, _, err := knowledge.LoadFor(checkout, repo.Path)
	if err != nil || k == nil {
		return err
	}
	cfg, _ := config.Load()
	if mode == "" {
		mode = knowledge.ModeContainer
		if cfg != nil {
			mode, _ = cfg.ModeForPlan(repo.Path, k.Plan)
		}
	}
	if ok, _ := lifecycle.TrustedHere(s.NewStateBase, repo.Path, k.Plan, mode); ok {
		return nil
	}
	diff := lifecycle.ReadableDiff(s.NewStateBase, repo.Path, k.Plan)
	prompt, err := lifecycle.TrustPrompt(k.Plan, diff)
	if err != nil { // no dialog: steps that cannot be shown are not approved
		return err
	}
	if system := askSystem(); system != "" {
		fmt.Fprintf(lw, "waiting for your answer in the window of %s\n", system)
	}
	text := verb + " " + repo.Name + "?\n\nIts plan runs host commands nobody approved on this machine.\n\n" + prompt
	if err := confirm(text, "nothing ran"); err != nil {
		return err
	}
	if _, err := lifecycle.TrustHere(s.NewStateBase, repo.Path, k.Plan); err != nil {
		return err
	}
	fmt.Fprintln(lw, "trusted the host steps on this machine")
	return nil
}

// lastLook is how long the look right before the native dialog can take: a page waits for
// it, and nothing there can stop it. A reset asks the upstream too.
const lastLook = 30 * time.Second

// previewReset is what a reset of project would do now. A checkout has an environment for
// each branch that it was on, and a reset is always the one of the branch that it is on.
// It only reads, so a look that does not come back in time stays behind.
func (s *Server) previewReset(ctx context.Context, checkout, project string, fromMain, sync bool) (p lifecycle.ResetPreview, err error) {
	type answer struct {
		p   lifecycle.ResetPreview
		err error
	}
	got := make(chan answer, 1)
	go func() {
		p, err := s.ResetPreview(ctx, checkout, fromMain, sync)
		got <- answer{p, err}
	}()
	select {
	case a := <-got:
		p, err = a.p, a.err
	case <-ctx.Done():
		return p, errors.New("git or Docker did not answer in time. Try again")
	}
	if err == nil && p.Project != project {
		err = fmt.Errorf("the checkout is on %s now. Switch it back to the branch of this environment to reset it", p.Branch)
	}
	return p, err
}

// streamReset confirms with a native dialog that names the volumes (and the
// blocked update), then streams the reset like a Start.
func (s *Server) streamReset(w http.ResponseWriter, repo *repos.Repo, checkout, project string, fromMain bool) {
	lw, finish := stream(w, "reset "+repo.Name)
	ctx, cancel := context.WithTimeout(context.Background(), lastLook)
	p, err := s.previewReset(ctx, checkout, project, fromMain, true)
	cancel()
	if err == nil {
		err = confirm(p.Describe(), "nothing was changed")
	}
	if err == nil {
		err = s.approveHostSteps(lw, repo, checkout, "", "Reset")
	}
	if err != nil {
		finish(err)
		return
	}
	s.doing.Store(p.Project, "Resetting…")
	defer s.doing.Delete(p.Project)
	lw.approved()
	finish(s.ResetEnv(lw, lw, p, s.events(lw)))
}

// streamStart answers with newline-delimited JSON: {"line": "..."} for each
// progress line as it happens, then one {"ok": bool, "message": "..."}. lockKey is the
// lock that the caller holds and gives back.
func (s *Server) streamStart(w http.ResponseWriter, repo *repos.Repo, checkout, branch string, req actionRequest, lockKey *string) {
	lw, finish := stream(w, "started "+repo.Name)
	if err := s.approveHostSteps(lw, repo, checkout, req.Mode, "Start"); err != nil {
		finish(err)
		return
	}
	if checkout == "" { // a branch without a worktree: create it first
		fmt.Fprintf(lw, "creating a worktree for %s\n", branch)
		wt, err := repos.AddWorktree(repo.Path, branch, "")
		if err != nil {
			finish(err)
			return
		}
		fmt.Fprintf(lw, "created %s%s\n", wt.Path, copiedNote(wt))
		checkout = wt.Path
		// the lock was the one of the repository: from here another branch of it can start
		key, _, err := lifecycle.CheckoutInstance(checkout, branch, s.NewStateBase, s.LegacyStateBase)
		if err == nil && !s.tryLockProject(key) { // the branch had an environment before
			err = errors.New(stillRunning)
		}
		if err != nil {
			finish(err)
			return
		}
		s.unlockProject(*lockKey)
		*lockKey = key
	}
	err := s.StartEnv(lw, lw, StartRequest{Checkout: checkout, Branch: branch, Repo: repo.Path, Mode: req.Mode, Trigger: TriggerDashboard, Observer: s.events(lw)})
	if err == nil && req.Sleep != nil { // only now its ports are known, and with them if it can wake again
		if err := s.sleepOrNot(lw.project, *req.Sleep); err != nil {
			lw.note = ". Auto sleep: " + err.Error()
		}
	}
	finish(err)
}

// sleepOrNot turns the auto sleep of an environment on or off. One that is on already keeps
// its minutes.
func (s *Server) sleepOrNot(project string, on bool) error {
	dir, _, _, _, err := s.resolveInstance(project)
	if err != nil {
		return err
	}
	if p, err := state.ReadIdle(dir); err != nil || p.Minutes > 0 == on {
		return err
	}
	return s.setIdle(project, map[bool]string{true: "on", false: "off"}[on])
}

// events hands the steps of a run to the page. The inventory in the cache does not have
// them, and the page asks for it when the run begins.
func (s *Server) events(lw *lineWriter) func(runs.Event) {
	return func(ev runs.Event) {
		s.cache.stale()
		lw.observe(ev)
	}
}

func flush(w http.ResponseWriter) {
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

// lineWriter turns written text into one {"line": ...} JSON object per line,
// tagged with the step that is running. Observe feeds it the run's state
// changes, which it sends as {"run": ...} once and {"step": ...} per change
// (design.md D12). Lines reach it already redacted by the run's step writers.
type lineWriter struct {
	w   http.ResponseWriter
	mu  sync.Mutex
	buf []byte

	step     string // running step: tags the lines; "" between steps
	run      int
	project  string
	steps    []streamStep
	announce bool
	failed   string // first failed step
	note     string // what a person must know besides, at the end of the answer
}

type streamStep struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	State string `json:"state"`
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			break
		}
		l.emit(string(l.buf[:i]))
		l.buf = l.buf[i+1:]
	}
	return len(p), nil
}

func (l *lineWriter) flushPartial() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.flushLocked()
}

func (l *lineWriter) flushLocked() {
	if len(l.buf) > 0 {
		l.emit(string(l.buf))
		l.buf = nil
	}
}

func (l *lineWriter) emit(line string) {
	if line = strings.TrimRight(line, "\r"); strings.TrimSpace(line) == "" {
		return
	}
	o := map[string]string{"line": line}
	if l.step != "" {
		o["step"] = l.step
	}
	l.send(o)
}

func (l *lineWriter) send(o any) {
	b, _ := json.Marshal(o)
	l.w.Write(append(b, '\n')) //nolint:errcheck // client gone
	flush(l.w)
}

// approved says that the person agreed in the native dialog: from here on it happens.
func (l *lineWriter) approved() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.send(map[string]bool{"approved": true})
}

// runInfo is the run id and the first failed step, for the final object.
func (l *lineWriter) runInfo() (int, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.run, l.failed
}

// observe turns one run event into stream objects. Pending events only
// collect the step list; the run object goes out before the first step
// moves, so it names every step of the run.
func (l *lineWriter) observe(ev runs.Event) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.run, l.project = ev.Run, ev.Project
	if ev.Step == "" {
		return
	}
	if ev.State == runs.Pending {
		l.steps = append(l.steps, streamStep{ID: ev.Step, Kind: ev.Kind, State: runs.Pending})
		return
	}
	l.flushLocked() // output so far belongs to the previous step
	if !l.announce {
		l.announce = true
		l.send(map[string]any{"run": map[string]any{"id": l.run, "project": l.project, "steps": l.steps}})
	}
	step := map[string]string{"id": ev.Step, "kind": ev.Kind, "state": ev.State}
	if ev.Reason != "" {
		step["reason"] = ev.Reason
	}
	l.send(map[string]any{"step": step})
	l.step = ""
	if ev.State == runs.StepRunning {
		l.step = ev.Step
	}
	if ev.State == runs.Failed && l.failed == "" {
		l.failed = ev.Step
	}
}
