package dashboard

import (
	"bytes"
	"cmp"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// Search or run a command is the dialog that finds a branch, a repository, a port or an
// action, and does what a person chooses. The server finds and writes the rows for each text
// that a person types (GET /fragments/palette). palette.js moves through them. A choice is a
// click on the row: it has what the button of that action has on the page, so the same code
// runs it. What takes data away is not here. It stays behind its menu.

// paletteGroup is one part of the list.
type paletteGroup struct {
	Title string
	Rows  []paletteRow
	Found int // how many there are. The rows can be fewer
}

// paletteRow is one line. Of the fields after Off a row has the ones of its action.
type paletteRow struct {
	N    int        // its place in the list, for its id
	Env  *branchRow // a branch with an environment
	Node bool       // a branch without one
	Icon string
	Name string
	Mono bool
	Note string
	Word string // what the choice does, when the row does not say it
	Off  string // why nothing can run it now

	Href    string // a page of the dashboard
	App     string // an address that opens in a new tab
	Action  string
	Ask     string
	Project string
	Service string
	Goto    string
	Theme   string
	Rescan  bool
	Copy    string
	Setup   string // the repository that an agent sets up
	Start   *paletteStart
}

// paletteStart is what Start a branch opens with.
type paletteStart struct{ Repo, Branch, Path, Name string }

// How many rows a group shows. The title of a longer one says how many there are.
const (
	paletteEnvs     = 6
	paletteBranches = 5
	paletteRepos    = 4
)

// paletteOf is what the text finds: branches with the actions of the best one, branches
// without an environment, repositories, and the places and commands of the dashboard. Without
// a text it is what a person needs most.
func paletteOf(text string, envs []branchRow, list []repos.Repo, proxy inventory.ProxyStatus) []paletteGroup {
	words := strings.Fields(strings.ToLower(text))
	var out []paletteGroup
	add := func(title string, limit int, rows []paletteRow) {
		if len(rows) > 0 {
			out = append(out, paletteGroup{Title: title, Rows: rows[:min(len(rows), limit)], Found: len(rows)})
		}
	}
	found := bestFirst(words, envs, func(b branchRow) (string, string) { return b.Branch, b.Search() + " " + portsOf(b) },
		func(a, b branchRow) int {
			return cmp.Or(trueFirst(a.View.Live, b.View.Live), b.Used.Compare(a.Used), cmp.Compare(a.Name(), b.Name()))
		})
	if len(words) == 0 {
		found = slices.DeleteFunc(found, func(b branchRow) bool { return !b.View.Live && b.View.Problem == "" })
	}
	var rows []paletteRow
	for _, b := range found {
		rows = append(rows, paletteRow{Env: &b, Name: b.Branch, Mono: true, Note: strings.Join(append([]string{b.AppName()}, portsWith(words, b)...), ", "), Href: "#environment/" + b.Project, App: openURL(b.View)})
	}
	add("Environments", paletteEnvs, rows)
	if b, ok := meant(words, found); ok {
		add("On "+cmp.Or(map[bool]string{true: b.Name()}[b.Trunk()], b.Branch), 20, actionRows(b))
	}
	if len(words) > 0 {
		add("Branches without an environment", paletteBranches, idleBranches(words, list, envs))
		rows = nil
		for _, r := range bestFirst(words, list, func(r repos.Repo) (string, string) { return r.Name, strings.ToLower(r.Name + " " + r.Path) },
			func(a, b repos.Repo) int {
				return cmp.Or(b.LastCommit.Compare(a.LastCommit), cmp.Compare(a.Path, b.Path))
			}) {
			rows = append(rows, paletteRow{Icon: "repo", Name: r.Name, Note: tildePath(r.Path), Href: string(repoAt(r.Path))})
		}
		add("Repositories", paletteRepos, rows)
	}
	add("Go to", 20, commandsOf(words, placeRows))
	add("Commands", 20, commandsOf(words, commandRows(proxy)))
	n := 0
	for _, g := range out {
		for i := range g.Rows {
			g.Rows[i].N, n = n, n+1
		}
	}
	return out
}

// meant is the branch that a text is about: the only one that it finds, or the one whose name
// fits better than every other one.
func meant(words []string, found []branchRow) (branchRow, bool) {
	rank := func(b branchRow) int { return nameRank(strings.ToLower(b.Branch), words) }
	if len(words) == 0 || len(found) == 0 || len(found) > 1 && rank(found[0]) == rank(found[1]) {
		return branchRow{}, false
	}
	return found[0], true
}

// bestFirst are the ones that have every word, in any place of what a person can know them
// by. The ones whose name begins with the text come first, then the ones that have it at the
// start of a part of the name. then puts the ones of one rank in order.
func bestFirst[T any](words []string, all []T, of func(T) (name, search string), then func(a, b T) int) []T {
	type fit struct {
		v    T
		rank int
	}
	var fits []fit
	for _, v := range all {
		name, search := of(v)
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(search, w) }) {
			fits = append(fits, fit{v, nameRank(strings.ToLower(name), words)})
		}
	}
	slices.SortStableFunc(fits, func(a, b fit) int { return cmp.Or(cmp.Compare(a.rank, b.rank), then(a.v, b.v)) })
	var out []T
	for _, f := range fits {
		out = append(out, f.v)
	}
	return out
}

// nameRank is how well a name fits: 0 when it begins with one of the words, 1 when a part of
// it does (feature/INVoices), 2 when it has one, and 3 when only something else has them.
func nameRank(name string, words []string) int {
	best := 3
	for _, w := range words {
		for at := 0; at < len(name); {
			i := strings.Index(name[at:], w)
			if i < 0 {
				break
			}
			at += i
			rank := 2
			if at == 0 {
				rank = 0
			} else if strings.ContainsRune("/-_. ", rune(name[at-1])) {
				rank = 1
			}
			best = min(best, rank)
			at += len(w)
		}
	}
	return best
}

// portsOf is every port of a branch, as the page writes them.
func portsOf(b branchRow) string {
	var all []string
	for _, s := range b.Services {
		for _, e := range (serviceRow{Service: s, Address: b.Address().Text}).Ports() {
			if e.Known && !e.Proxied {
				all = append(all, strings.ToLower(s.Name)+portText(e))
			}
		}
	}
	return strings.Join(all, " ")
}

// portsWith says why a branch is there when neither its name nor its repository has a word:
// "db on :27451".
func portsWith(words []string, b branchRow) []string {
	var out []string
	for _, s := range b.Services {
		for _, e := range (serviceRow{Service: s, Address: b.Address().Text}).Ports() {
			port := portText(e)
			if !e.Known || e.Proxied {
				continue
			}
			if slices.ContainsFunc(words, func(w string) bool {
				return !strings.Contains(strings.ToLower(b.Name()), w) && strings.Contains(strings.ToLower(s.Name)+port, w)
			}) {
				out = append(out, s.Name+" on "+port)
			}
		}
	}
	return out
}

// urlPort is the port of a connection string. A service can have others beside it.
var urlPort = regexp.MustCompile(`^[a-z0-9+]+://(?:[^/]*@)?[^/@]*(:[0-9]+)(?:/|$)`)

// actionRows are what a person can do to a branch: what it waits for comes first, and Stop
// comes last, so that nobody gets there by one key too many.
func actionRows(b branchRow) []paletteRow {
	at := "#environment/" + b.Project
	icons := map[string]string{inventory.ActWake: "wake", inventory.ActUp: "play", inventory.ActRestart: "restart", inventory.ActDown: "stop"}
	action := func(ids ...string) (out []paletteRow) {
		for _, a := range b.View.Actions {
			if !slices.Contains(ids, a.ID) {
				continue
			}
			r := paletteRow{Icon: icons[a.ID], Name: a.Label, Action: a.ID, Project: b.Project, Service: a.Service, Off: b.View.Blocked}
			switch {
			case a.ID == inventory.ActWake && r.Off == "":
				r.Action, r.App = "", a.URL // a visit wakes it
			case a.ID == inventory.ActRestart && a.Service == "":
				services, apps := b.RestartTargets()
				r.Note = plural(len(services)+len(apps), "service")
			case a.ID == inventory.ActDown:
				r.Note = "Keeps its data"
			}
			out = append(out, r)
		}
		return out
	}
	out := action(inventory.ActUp, inventory.ActWake)
	if a := b.View.Action(inventory.ActOpen); a != nil {
		out = append(out, paletteRow{Icon: "open", Name: "Open the app", Note: b.Address().Text, App: a.URL})
	}
	out = append(out, paletteRow{Icon: "logs", Name: "Show logs", Href: at + "/logs"})
	out = append(out, action(inventory.ActRestart)...)
	for _, s := range b.Services {
		if s.ConnectionURL == "" {
			continue
		}
		note := s.Name
		if m := urlPort.FindStringSubmatch(s.ConnectionURL); m != nil {
			note += " on " + m[1]
		}
		what := "database"
		if s.Kind == "redis" {
			what = "Redis"
		}
		out = append(out, paletteRow{Icon: "copy", Name: "Copy the " + what + " URL", Note: note, Copy: s.ConnectionURL, Project: b.Project, Service: s.Name})
	}
	out = append(out, paletteRow{Icon: "variables", Name: "Variables", Href: at + "/variables"})
	return append(out, action(inventory.ActDown)...)
}

// idleBranches are the branches of the last scan that no environment has now: a start or a
// removal can be newer than the scan. A repository that nobody set up cannot start one, and
// the row offers that first.
func idleBranches(words []string, list []repos.Repo, envs []branchRow) []paletteRow {
	type place struct{ path, branch string } // of a checkout, or of a repository
	busy := map[place]bool{}
	for _, e := range envs {
		busy[place{e.Root, e.Branch}], busy[place{e.Main(), e.Branch}] = true, true
	}
	type idle struct {
		repo       repos.Repo
		name, path string // the checkout, "" without one
		branch     string
		at         time.Time
	}
	var all []idle
	for _, r := range list {
		for _, w := range r.Worktrees {
			if !busy[place{w.Path, w.Branch}] {
				all = append(all, idle{r, branchLabel(w.Branch), w.Path, w.Branch, w.LastCommit})
			}
		}
		for _, b := range r.Branches {
			if !busy[place{r.Path, b.Name}] {
				all = append(all, idle{r, b.Name, "", b.Name, b.LastCommit})
			}
		}
	}
	var out []paletteRow
	for _, i := range bestFirst(words, all, func(i idle) (string, string) { return i.name, strings.ToLower(i.repo.Name + " " + i.name) },
		func(a, b idle) int {
			return cmp.Or(b.at.Compare(a.at), cmp.Compare(a.name, b.name), cmp.Compare(a.repo.Path, b.repo.Path))
		}) {
		row := paletteRow{Node: true, Name: i.name, Mono: true, Note: i.repo.Name}
		if !i.at.IsZero() {
			row.Note += ", " + ago(i.at)
		}
		if i.repo.Readiness == repos.Ready {
			row.Word, row.Start = "Start", &paletteStart{i.repo.Path, i.branch, i.path, i.name}
		} else {
			row.Word, row.Setup = "Set up", i.repo.Path
		}
		out = append(out, row)
	}
	return out
}

// command is a place or a command, with other words that a person can know it by.
type command struct {
	paletteRow
	also string
}

var placeRows = []command{
	{paletteRow{Icon: "environments", Name: "Environments", Goto: "environments"}, "instances branches"},
	{paletteRow{Icon: "repo", Name: "Repositories", Goto: "repos"}, "repos projects"},
	{paletteRow{Icon: "process", Name: "Processes", Goto: "processes"}, "local apps host"},
	{paletteRow{Icon: "disk", Name: "Disk", Goto: "disk"}, "space clean up free prune docker"},
	{paletteRow{Icon: "settings", Name: "Settings", Goto: "settings"}, "folders secrets address preferences"},
}

func commandRows(proxy inventory.ProxyStatus) []command {
	turn := command{paletteRow{Icon: "play", Name: "Start the proxy", Note: "Addresses without a port", Action: "proxy-up"}, "engine"}
	if proxy.Running {
		turn = command{paletteRow{Icon: "stop", Name: "Stop the proxy\u2026", Action: "proxy-down", Ask: "proxy"}, "engine"}
	}
	return []command{
		{paletteRow{Icon: "plus", Name: "Start a branch\u2026", Start: &paletteStart{}}, "new environment run"},
		turn,
		{paletteRow{Icon: "refresh", Name: "Rescan the folders", Rescan: true}, "repositories refresh"},
		{paletteRow{Icon: "sun", Name: "Light theme", Theme: "light"}, "appearance colour color"},
		{paletteRow{Icon: "moon", Name: "Dark theme", Theme: "dark"}, "appearance colour color"},
		{paletteRow{Icon: "laptop", Name: "Theme of the system", Theme: "system"}, "appearance colour color"},
	}
}

// commandsOf are the ones that have the words. Without a text the themes and the scan stay
// away: nobody opens the dialog for them.
func commandsOf(words []string, all []command) []paletteRow {
	var out []paletteRow
	for _, c := range bestFirst(words, all, func(c command) (string, string) { return c.Name, strings.ToLower(c.Name + " " + c.also) }, func(a, b command) int { return 0 }) {
		if len(words) > 0 || c.Theme == "" && !c.Rescan {
			out = append(out, c.paletteRow)
		}
	}
	return out
}

// handlePalette serves GET /fragments/palette?q=TEXT. A person types, so it takes what the
// dashboard knows, and waits neither for Docker nor for a scan.
func (s *Server) handlePalette(w http.ResponseWriter, r *http.Request) {
	inv, err := s.cache.known(s.inventoryOptions())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var envs []branchRow
	for _, t := range buildTrees(s.decide(inv, time.Now()), nil) { // collect asks the disk about each repository
		envs = append(append(envs, t.Rows...), t.Folded...)
	}
	var list []repos.Repo
	if res := s.knownRepos(); res != nil {
		list = res.Repos
	}
	text := strings.TrimSpace(r.URL.Query().Get("q"))
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "palette", map[string]any{"Text": text, "Groups": paletteOf(text, envs, list, inv.Proxy)}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b.Bytes()) //nolint:errcheck // client gone
}
