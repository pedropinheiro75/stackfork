package dashboard

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/live"
)

// The Environments list draws each repository as a stack. One branch is its
// trunk and the others fork from it, each in its own colour. The server writes
// the HTML, for the first page and for every poll (GET /fragments/environments).
// app.js puts it in place, filters it and remembers what is open.

// foldAfter is how many stopped branches of a repository keep a row of their
// own. More than that share one line that opens.
const foldAfter = 3

// pageView is what the page and its fragment show.
type pageView struct {
	Version string
	Token   string
	Docker  inventory.DockerStatus
	Proxy   inventory.ProxyStatus
	// Loading: the first inventory is still being read. The page renders at
	// once and app.js asks for the rest.
	Loading  bool
	Total    int
	Running  int
	Pills    []filterPill
	Problems int
	Repos    []repoTree
	First    firstRun // while there is no branch
	Resume   bool     // start what was running when Docker comes back
	Procs    procPage
	Disk     diskView // of the banner and the sidebar
}

// filterPill is one state that the list can be narrowed to.
type filterPill struct {
	Key, Label, Dot string
	N               int
}

// repoTree is one repository and its branches.
type repoTree struct {
	App     string
	Root    string // its main checkout
	Rank    int    // its place when what runs comes first
	Used    int64  // the last activity in it, in Unix milliseconds
	Summary string
	Live    *chipView
	Rows    []branchRow
	Folded  []branchRow
}

// branchRow is one branch: its place in the drawing, its state and what can be
// done with it.
type branchRow struct {
	inventory.Instance
	Commands []string // the CLI commands of its menu: down, then the ones that warnings name
	Last     bool     // the trunk ends here
}

// Path is the main checkout as a person writes it.
func (r repoTree) Path() string { return tildePath(r.Root) }

// FoldedNames is the start of the list of the folded branches.
func (r repoTree) FoldedNames() string {
	var names []string
	for _, b := range r.Folded[:min(len(r.Folded), 3)] {
		names = append(names, b.Branch)
	}
	s := strings.Join(names, ", ")
	if more := len(r.Folded) - len(names); more > 0 {
		s += fmt.Sprintf(" and %d more", more)
	}
	return s
}

// pageOf builds the view of an inventory. liveOf is the live mode of each
// repository that has it on, by the path of its main checkout.
func pageOf(inv inventory.Inventory, liveOf map[string]chipView) pageView {
	p := pageView{Docker: inv.Docker, Proxy: inv.Proxy, Total: len(inv.Instances), Repos: buildTrees(inv.Instances, liveOf)}
	count := map[string]int{}
	for _, in := range inv.Instances {
		count[filterKey(in.View)]++
		if in.View.Problem != "" {
			p.Problems++
		}
	}
	p.Running = count[inventory.StateRunning]
	p.Procs = processesOf(p.Repos, time.Now())
	for _, f := range filters {
		if f.N = count[f.Key]; f.N > 0 {
			p.Pills = append(p.Pills, f)
		}
	}
	return p
}

// filters are the states in the order of the pills: what runs, what needs a
// look, what rests.
var filters = []filterPill{
	{Key: "running", Label: "Running", Dot: "ok"},
	{Key: "partial", Label: "Partial", Dot: "attention"},
	{Key: "unconfirmed", Label: "Not confirmed", Dot: "attention"},
	{Key: "progress", Label: "In progress", Dot: "busy"},
	{Key: "unknown", Label: "Unknown", Dot: "unknown"},
	{Key: "sleeping", Label: "Sleeping", Dot: "off"},
	{Key: "stopped", Label: "Stopped", Dot: "stopped"},
	{Key: "missing", Label: "Missing", Dot: "failed"},
}

// filterKey is the pill that a view belongs to.
func filterKey(v inventory.View) string {
	switch v.State {
	case inventory.ViewStarting, inventory.ViewChanging:
		return "progress"
	case inventory.StateMissingCheckout, inventory.StateMissingBranch:
		return "missing"
	}
	return v.State
}

// buildTrees groups the branches by repository and puts them in order. What
// runs comes first, then the newest activity, then the name.
func buildTrees(instances []inventory.Instance, liveOf map[string]chipView) []repoTree {
	byRoot := map[string]*repoTree{}
	var order []*repoTree
	running := map[*repoTree]bool{}
	for _, in := range instances {
		// a record that cannot be read has only its project name
		in.Branch = cmp.Or(in.Branch, in.Project)
		root := cmp.Or(mainOf(in), in.Project)
		r := byRoot[root]
		if r == nil {
			r = &repoTree{App: appName(in), Root: root}
			byRoot[root] = r
			order = append(order, r)
		}
		r.Rows = append(r.Rows, branchRow{Instance: in, Commands: cliCommands(in)})
		r.Used = max(r.Used, in.Used.UnixMilli())
		running[r] = running[r] || in.View.Live
	}
	slices.SortStableFunc(order, func(a, b *repoTree) int {
		return cmp.Or(trueFirst(running[a], running[b]), cmp.Compare(b.Used, a.Used), cmp.Compare(a.App, b.App), cmp.Compare(a.Root, b.Root))
	})
	out := make([]repoTree, len(order))
	for i, r := range order {
		var views []inventory.View
		for _, b := range r.Rows {
			views = append(views, b.View)
		}
		r.Rank, r.Summary = i, summaryOf(views)
		if c, ok := liveOf[r.Root]; ok {
			r.Live = &c
		}
		slices.SortStableFunc(r.Rows, func(a, b branchRow) int {
			return cmp.Or(cmp.Compare(a.rank(), b.rank()), cmp.Compare(a.Branch, b.Branch), cmp.Compare(a.Project, b.Project))
		})
		if quiet := slices.IndexFunc(r.Rows, branchRow.quiet); quiet >= 0 && len(r.Rows)-quiet > foldAfter {
			r.Rows, r.Folded = r.Rows[:quiet:quiet], r.Rows[quiet:]
		}
		if len(r.Folded) > 0 {
			r.Folded[len(r.Folded)-1].Last = true
		} else {
			r.Rows[len(r.Rows)-1].Last = true
		}
		out[i] = *r
	}
	return out
}

func trueFirst(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return -1
	}
	return 1
}

// rank is the place of a branch in its repository: the trunk, what is on, what
// sleeps, what needs a look, and what rests.
func (b branchRow) rank() int {
	switch {
	case b.Trunk():
		return 0
	case b.View.Live:
		return 1
	case b.View.State == inventory.ViewSleeping:
		return 2
	case !b.quiet():
		return 3
	}
	return 4
}

// quiet is a stopped branch that asks for nothing. Only these fold.
func (b branchRow) quiet() bool {
	return !b.Trunk() && b.View.State == inventory.StateStopped && b.View.Problem == "" && b.Cleanup == nil
}

// summaryOf is the text next to the name of a repository. How many run is
// enough when some do. Else it counts what its branches do.
func summaryOf(views []inventory.View) string {
	if len(views) == 1 {
		return strings.TrimSuffix(views[0].Label, "\u2026")
	}
	up := 0
	for _, v := range views {
		if v.State == inventory.StateRunning {
			up++
		}
	}
	if up > 0 {
		return fmt.Sprintf("%d of %d running", up, len(views))
	}
	var parts []string
	for _, c := range stateCounts(views) {
		parts = append(parts, c.Label)
	}
	return cmp.Or(strings.Join(parts, ", "), "Stopped")
}

// AppName is the repository that the branch belongs to, and Main its path.
func (b branchRow) AppName() string { return appName(b.Instance) }
func (b branchRow) Main() string    { return mainOf(b.Instance) }

// Name is the branch for a person who does not see the row around it.
func (b branchRow) Name() string { return b.AppName() + " " + b.Branch }

// Trunk is the branch that the others fork from.
func (b branchRow) Trunk() bool { return b.Lane == 0 }

// Node is how the drawing shows the branch: on is a filled node in its colour,
// sleep a hollow one on a dashed line, and off a grey one.
func (b branchRow) Node() string {
	switch b.View.State {
	case inventory.StateRunning, inventory.StatePartial, inventory.ViewStarting, inventory.ViewChanging, inventory.ViewUnconfirmed:
		return "on"
	case inventory.ViewSleeping:
		return "sleep"
	}
	return "off"
}

// FilterKey is the pill that keeps the row on the page.
func (b branchRow) FilterKey() string { return filterKey(b.View) }

// Search is the text that Find a branch looks in.
func (b branchRow) Search() string {
	return strings.ToLower(strings.Join([]string{b.AppName(), b.Project, b.Branch, b.Root, b.RelRoot, b.Hostname}, " "))
}

// address is the second line of a row: where the branch answers, or would.
type address struct{ Text, URL string }

func (b branchRow) Address() address {
	if a := b.View.Action(inventory.ActOpen); a != nil {
		return address{bareURL(a.URL), a.URL}
	}
	if b.WakeURL != "" {
		return address{Text: bareURL(b.WakeURL)}
	}
	return address{Text: cmp.Or(b.Hostname, b.RelRoot, b.Root)}
}

// bareURL is the host and the path of a URL.
func bareURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}
	return u.Host + strings.TrimSuffix(u.EscapedPath(), "/")
}

// MemoryText is what the row says about memory. Nothing is measured before the
// second reading, nor while Docker does not answer.
func (b branchRow) MemoryText() string {
	n, err := strconv.Atoi(strings.TrimSuffix(b.Memory, " MiB"))
	switch {
	case err != nil:
		return "\u2014"
	case n >= 1024: // in the units of the Project page
		return fmt.Sprintf("%.1f GB", float64(n)/1024)
	}
	return fmt.Sprintf("%d MB", n)
}

// serviceTile is one service in the row of a branch.
type serviceTile struct {
	Kind, Title string
	Off         bool
}

// maxTiles keeps the services of a row on one line.
const maxTiles = 4

// Tiles are the containers of the branch. A finished job, a service that this
// mode leaves out and an optional one stay in the open list.
func (b branchRow) Tiles() []serviceTile {
	var out []serviceTile
	for _, s := range b.Services {
		if s.Host != nil || s.Finished || s.LeftOut || s.State == inventory.ServiceOptional {
			continue
		}
		out = append(out, serviceTile{Kind: s.Logo(), Title: s.Name + ": " + serviceChip(s).Label, Off: s.State != "running" && s.State != "starting"})
	}
	return out
}

// FirstTiles are the ones that fit, and MoreTiles counts the rest.
func (b branchRow) FirstTiles() []serviceTile {
	t := b.Tiles()
	return t[:min(len(t), maxTiles)]
}
func (b branchRow) MoreTiles() int { return max(0, len(b.Tiles())-maxTiles) }

// hostTile counts the local apps of a branch, which share one tile.
type hostTile struct {
	N     int
	Title string
	Off   bool
}

func (b branchRow) HostTile() *hostTile {
	t := hostTile{Off: true}
	var names []string
	for _, s := range b.Services {
		if s.Host == nil || s.State == "finished" {
			continue
		}
		t.N++
		names = append(names, s.Label)
		t.Off = t.Off && s.State != "running" && s.State != "starting"
	}
	if t.N == 0 {
		return nil
	}
	t.Title = plural(t.N, "local app") + ": " + strings.Join(names, ", ")
	return &t
}

// rowButton is an action of the rule with a place on the row.
type rowButton struct {
	inventory.Action
	Icon string
	// Word shows the label. The others are icons, and the label is their name.
	Word bool
}

// Buttons are the actions that the row shows, in one order on every row: what
// to do first, open, restart, stop. MenuActions has the others.
func (b branchRow) Buttons() []rowButton {
	var out []rowButton
	at := func(id string) *inventory.Action { return b.View.Action(id) }
	if len(b.View.Actions) > 0 {
		switch a := b.View.Actions[0]; a.ID {
		case inventory.ActUp:
			out = append(out, rowButton{a, "play", true})
		case inventory.ActWake:
			out = append(out, rowButton{a, "wake", true})
		case inventory.ActClean:
			out = append(out, rowButton{a, "trash", true})
		case inventory.ActRun:
			out = append(out, rowButton{a, "logs", false})
		case inventory.ActRestart: // of one local app: the whole branch is an icon
			out = append(out, rowButton{a, "restart", true})
		}
	}
	if a := at(inventory.ActOpen); a != nil {
		out = append(out, rowButton{*a, "open", false})
	}
	if a := at(inventory.ActRestart); a != nil && b.View.State == inventory.StateRunning {
		out = append(out, rowButton{*a, "restart", false})
	}
	if a := at(inventory.ActDown); a != nil && b.View.Live {
		out = append(out, rowButton{*a, "stop", false})
	}
	return out
}

// menuAction is an action of the rule in the menu of a row. The narrow ones have
// a button too, except on a phone, where the row has space for the first only.
type menuAction struct {
	inventory.Action
	Icon   string
	Narrow bool
}

func (b branchRow) MenuActions() []menuAction {
	icons := map[string]string{inventory.ActWake: "wake", inventory.ActOpen: "open", inventory.ActUp: "play", inventory.ActDown: "stop", inventory.ActRestart: "restart"}
	buttons := b.Buttons()
	var out []menuAction
	for _, a := range b.View.Actions {
		at := slices.IndexFunc(buttons, func(r rowButton) bool { return r.Action == a })
		if at != 0 && icons[a.ID] != "" {
			out = append(out, menuAction{a, icons[a.ID], at > 0})
		}
	}
	return out
}

// OnlyNarrow says that every action of the rule has a button on a wide page.
func (b branchRow) OnlyNarrow() bool {
	return !slices.ContainsFunc(b.MenuActions(), func(a menuAction) bool { return !a.Narrow })
}

// serviceRow is one service in the open list of a branch.
type serviceRow struct {
	Project string
	Service inventory.Service
	Files   []string
	Use     bool   // the page of a branch has a place for the CPU and the memory
	Address string // of the branch
	Can     bool   // it can start and stop now: a container needs Docker, and nothing can while its branch goes
	Word    bool   // its Start has the word: the row waits for it
	Gone    bool   // the folder or the branch is gone: the app can stop, and never start again
}

// Ports are the endpoints of the service. The one that the proxy adds shows while
// the service runs, and only when the row of the branch does not have it already.
func (s serviceRow) Ports() []inventory.Endpoint {
	return slices.DeleteFunc(slices.Clone(s.Service.Endpoints), func(e inventory.Endpoint) bool {
		return e.Proxied && (s.Service.State != "running" || bareURL(e.URL) == s.Address)
	})
}

// Down offers Start in place of Stop.
func (s serviceRow) Down() bool { return s.Service.State != "running" && s.Service.State != "starting" }

func serviceOf(b branchRow, s inventory.Service) serviceRow {
	return serviceRow{Project: b.Project, Service: s, Files: b.Files, Address: b.Address().Text, Can: b.View.Blocked == "" || s.Kind == "host" && !b.View.Locked}
}

// menuLink is one more address of a branch. Off says why it does not open now.
type menuLink struct {
	inventory.AppLink
	Off string
}

// OtherLinks are the addresses besides the app. Only the rule offers the app: a
// branch that goes to sleep has none, and the menu must not bring it back. A link
// that a person named stays in its place while it cannot open.
func (b branchRow) OtherLinks() []menuLink {
	var out []menuLink
	app, _ := inventory.OpenApp(b.Apps, b.EntryNone, true)
	for i, a := range b.Apps {
		switch {
		case app == &b.Apps[i]:
		case a.Running && isWeb(a.URL):
			out = append(out, menuLink{AppLink: a})
		case a.Source == "link" && !a.Running:
			out = append(out, menuLink{a, cmp.Or(a.Warning, a.Hint, "starts with the stack")})
		}
	}
	return out
}

func isWeb(u string) bool { return strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") }

// HostHint is how to start the app of a branch that only knowledge knows.
func (b branchRow) HostHint() string { return hostHint(b.Apps) }

// endOf is the last line of a log.
func endOf(text string) string {
	lines := strings.Split(strings.TrimSpace(text), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// portText is the short form of an endpoint: its port, and the path if it has
// one. The port of the proxy is the same for every branch, so it says that.
func portText(e inventory.Endpoint) string {
	s := strings.TrimPrefix(strings.TrimPrefix(e.URL, "https://"), "http://")
	i := strings.IndexByte(s, ':')
	switch {
	case e.Proxied && i >= 0:
		return "proxy " + s[i:]
	case e.Proxied:
		return "proxy"
	case i >= 0:
		return s[i:]
	}
	return s
}

// glyphName is the shape of a state on the icon sheet. The CLI and the macOS
// menu show the character itself.
func glyphName(c chipView) string {
	if c.Label == "Sleeping" {
		return "moon"
	}
	return cmp.Or(map[string]string{glyphOK: "dot", glyphPartial: "half", glyphAttention: "half", glyphBusy: "arc", glyphFailed: "slash", glyphOff: "ring"}[c.Glyph], "ask")
}

// liveTags are the repositories that have live mode on.
func (s *Server) liveTags() map[string]chipView {
	if s.Live == nil {
		return nil
	}
	s.repos.mu.Lock()
	cur := s.repos.res
	s.repos.mu.Unlock()
	if cur == nil {
		return nil
	}
	cfg, _ := config.Load()
	out := map[string]chipView{}
	for root, v := range s.liveViews(cur.Repos, cfg) {
		switch {
		case !v.Enabled:
		case v.State == live.StatePaused:
			out[root] = chipView{Class: "attention", Label: "Live paused", Title: v.Reason}
		default:
			out[root] = chipView{Class: "ok", Label: "Live", Title: v.Chip.Title}
		}
	}
	return out
}

func (s *Server) page(inv inventory.Inventory) pageView {
	p := pageOf(inv, s.liveTags())
	p.Version, p.Token = s.Version, s.Token
	cfg, err := config.Load()
	if err != nil {
		cfg = &config.Config{}
	}
	p.Resume = err != nil || cfg.ResumeEnabled()
	if p.Total == 0 {
		roots := cfg.ResolvedRoots()
		p.First = firstRunOf(cfg, roots, s.foundIn(roots))
	}
	p.Disk = s.disk.known()
	p.Disk.Away = inv.Docker.Silent()
	return p
}

// handleEnvironmentsFragment is what changes on the page between two polls: the
// list, its filters, the engine card and the status bar.
func (s *Server) handleEnvironmentsFragment(w http.ResponseWriter, _ *http.Request) {
	inv, err := s.cardInventory()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&buf, "parts", s.page(inv)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

// treeData is the list as data, for a client that draws it by itself: the menu
// of the Mac. The order, the words, the fold and the colours are the page's.
type treeData struct {
	Running   int        `json:"running"`
	Total     int        `json:"total"`
	Docker    string     `json:"docker"`               // running, idle or silent
	ProxyPort int        `json:"proxy_port,omitempty"` // 0 while the proxy is stopped
	Repos     []treeRepo `json:"repos"`
}

type treeRepo struct {
	Name     string       `json:"name"`
	Path     string       `json:"path"`
	Summary  string       `json:"summary"`
	Branches []treeBranch `json:"branches"`
	Folded   []treeBranch `json:"folded,omitempty"` // stopped branches that share one line
}

type treeBranch struct {
	Project string         `json:"project"`
	Branch  string         `json:"branch"`
	Lane    int            `json:"lane,omitempty"` // 0 is the trunk
	Node    string         `json:"node"`           // on, sleep or off
	View    inventory.View `json:"view"`
	Buttons []string       `json:"buttons,omitempty"` // the actions of the view that the row shows, in its order
}

func dataOf(p pageView) treeData {
	d := treeData{Running: p.Running, Total: p.Total, Docker: "running", Repos: []treeRepo{}}
	switch {
	case p.Docker.Deferred:
		d.Docker = "idle"
	case p.Docker.Silent():
		d.Docker = "silent"
	}
	if p.Proxy.Running {
		d.ProxyPort = p.Proxy.Port
	}
	branches := func(rows []branchRow) []treeBranch {
		out := []treeBranch{}
		for _, b := range rows {
			t := treeBranch{Project: b.Project, Branch: b.Branch, Lane: b.Lane, Node: b.Node(), View: b.View}
			for _, button := range b.Buttons() {
				t.Buttons = append(t.Buttons, button.ID)
			}
			out = append(out, t)
		}
		return out
	}
	for _, r := range p.Repos {
		d.Repos = append(d.Repos, treeRepo{r.App, r.Root, r.Summary, branches(r.Rows), branches(r.Folded)})
	}
	return d
}

func (s *Server) handleEnvironments(w http.ResponseWriter, _ *http.Request) {
	inv, err := s.cardInventory()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(dataOf(pageOf(inv, nil))) // no client is left to answer when this fails
}

// handleIndex is the page. It waits IndexWait for the first inventory.
func (s *Server) handleIndex(w http.ResponseWriter, _ *http.Request) {
	type collected struct {
		inv inventory.Inventory
		err error
	}
	ch := make(chan collected, 1)
	go func() {
		inv, err := s.collect()
		ch <- collected{inv, err}
	}()
	var data pageView
	select {
	case c := <-ch:
		if c.err != nil {
			http.Error(w, c.err.Error(), http.StatusInternalServerError)
			return
		}
		data = s.page(c.inv)
	case <-time.After(IndexWait):
		// Docker is slow: show the shell now. The collection keeps running and
		// warms the cache for the poll that app.js makes at once.
		data = s.page(inventory.Inventory{Docker: inventory.DockerStatus{Reachable: true}})
		data.Loading = true
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := indexTemplate.Execute(w, data); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
