package dashboard

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// paletteEnv is a machine with five environments in two repositories.
func paletteEnv() []branchRow {
	now := time.Now()
	port := func(name, kind string, n int) inventory.Service {
		return inventory.Service{Name: name, Kind: kind, State: "running", Endpoints: []inventory.Endpoint{{Scheme: "http", URL: fmt.Sprintf("http://web.localhost:%d", n), Known: true}, {Scheme: "http", URL: "http://web.localhost:26607", Known: true, Proxied: true}, {Scheme: "tcp", URL: ""}}}
	}
	in := func(app, project, branch, state string, main bool, ago time.Duration, services ...inventory.Service) inventory.Instance {
		return with(inst(app, project, branch, state, main, now.Add(-ago)), func(i *inventory.Instance) { i.Services = services })
	}
	db, cache := port("db", "postgres", 27452), port("cache", "redis", 27453)
	db.ConnectionURL, cache.ConnectionURL = "postgres://app:<password>@127.0.0.1:27452/app", "redis://127.0.0.1:27453"
	db.Endpoints = append([]inventory.Endpoint{{Scheme: "tcp", URL: "127.0.0.1:27499", Known: true}}, db.Endpoints...) // a port beside the one of the database
	invoices := in("web", "sf-inv", "feature/invoices", "running", false, time.Hour, port("app", "node", 27451), db, cache, inventory.Service{Name: "migrate", State: "stopped", Finished: true})
	invoices.Apps = []inventory.AppLink{{Label: "App", Source: "entry", Running: true, URL: "http://web-invoices.localhost"}}
	all := []inventory.Instance{
		in("web", "sf-web", "main", "running", true, 2*time.Hour),
		decided(invoices),
		in("web", "sf-old", "chore/old-invoice", "stopped", false, 30*time.Hour),
		in("api", "sf-api", "main", "stopped", true, 50*time.Hour),
		with(in("api", "sf-seed", "fix/seed", "stopped", false, 40*time.Hour), func(i *inventory.Instance) { i.SeedCommand = "stackfork seed" }),
	}
	var rows []branchRow
	for _, t := range buildTrees(all, nil) {
		rows = append(append(rows, t.Rows...), t.Folded...)
	}
	return rows
}

func paletteScan() []repos.Repo {
	now := time.Now()
	return []repos.Repo{
		{Name: "web", Path: "/src/web", Readiness: repos.Ready, LastCommit: now.Add(-time.Hour), Worktrees: []repos.Worktree{
			{Path: "/src/web", Branch: "main", Main: true, Instance: &inventory.InstanceRef{Project: "sf-web"}},
			{Path: "/src/web/.worktrees/gone", Branch: "chore/gone", Instance: &inventory.InstanceRef{Project: "sf-gone"}}, // somebody removed its environment since then
			{Path: "/src/web/.worktrees/pdf", Branch: "chore/invoice-pdf", LastCommit: now.Add(-73 * time.Hour)},
			{Path: "/src/web/.worktrees/x", Branch: "detached-1a2b3c4d"},
		}, Branches: []repos.Branch{{Name: "invoice-tax", LastCommit: now.Add(-24 * time.Hour * 6)}, {Name: "feature/invoices"}}}, // and somebody started this one
		{Name: "docs", Path: "/src/docs", Readiness: repos.Unknown, LastCommit: now.Add(-9 * time.Hour), Branches: []repos.Branch{{Name: "invoices", LastCommit: now.Add(-2 * time.Hour)}}},
	}
}

// saysPalette is the list as a person reads it.
func saysPalette(groups []paletteGroup) string {
	var out []string
	for _, g := range groups {
		title := g.Title
		if g.Found > len(g.Rows) {
			title += fmt.Sprintf(" (%d of %d)", len(g.Rows), g.Found)
		}
		var rows []string
		for _, r := range g.Rows {
			s := r.Name
			if r.Note != "" {
				s += " <" + r.Note + ">"
			}
			if r.Word != "" {
				s += " [" + r.Word + "]"
			}
			rows = append(rows, s)
		}
		out = append(out, title+": "+strings.Join(rows, ", "))
	}
	return strings.Join(out, "\n")
}

// What a text finds, and in which order.
func TestPaletteOf(t *testing.T) {
	on := "On feature/invoices: Open the app <web-invoices.localhost>, Show logs, Restart <3 services>, Copy the database URL <db on :27452>, Copy the Redis URL <cache on :27453>, Variables, Stop <Keeps its data>"
	for text, want := range map[string]string{
		// what runs or needs a look, and where a person can go
		"": "Environments: feature/invoices <web>, main <web>, fix/seed <api>\n" +
			"Go to: Environments, Repositories, Processes, Disk, Settings\n" +
			"Commands: Start a branch\u2026, Start the proxy <Addresses without a port>",
		// the start of a part of the name comes before the middle of one
		" INVOICES ": "Environments: feature/invoices <web>\n" + on + "\n" +
			"Branches without an environment: invoices <docs, 2 h ago> [Set up]",
		// two names fit as well, so nobody says which one is meant. Of the ones without an
		// environment the one that begins with it is first, although it is older
		"invoice": "Environments: feature/invoices <web>, chore/old-invoice <web>\n" +
			"Branches without an environment: invoices <docs, 2 h ago> [Set up], invoice-tax <web, 6 d ago> [Start], chore/invoice-pdf <web, 3 d ago> [Start]",
		// every word has to be there, in any place
		"web feat": "Environments: feature/invoices <web>\n" + on,
		"feat api": "",
		// a port, and the service that has it
		"27452": "Environments: feature/invoices <web, db on :27452>\n" + on,
		"26607":    "", // the port of the proxy is the one of every branch
		"27499": "Environments: feature/invoices <web, db on :27499>\n" + on,
		"gone":  "Branches without an environment: chore/gone <web> [Start]",
		":2745": "Environments: feature/invoices <web, app on :27451, db on :27452, cache on :27453>\n" + on,
		// a repository, also by its folder. The name of an environment that only its repository has
		// means none of them
		"api":  "Environments: fix/seed <api>, main <api>",
		"docs": "Branches without an environment: invoices <docs, 2 h ago> [Set up]\nRepositories: docs </src/docs>",
		"seed": "Environments: fix/seed <api>\nOn fix/seed: Start, Show logs, Variables",
		// a checkout on no branch has the name that the pages give it
		"detached": "Branches without an environment: detached @ 1a2b3c4 <web> [Start]",
		// words that a person can know a place by
		"prune":      "Go to: Disk",
		"theme":      "Commands: Theme of the system, Light theme, Dark theme",
		"proxy":      "Commands: Start the proxy <Addresses without a port>",
		"appearance": "Commands: Light theme, Dark theme, Theme of the system",
		"rescan":     "Commands: Rescan the folders",
		"nothing":    "",
	} {
		if got := saysPalette(paletteOf(text, paletteEnv(), paletteScan(), inventory.ProxyStatus{})); got != want {
			t.Errorf("%q finds\n%s\nwant\n%s", text, got, want)
		}
	}
	if got := saysPalette(paletteOf("proxy", nil, nil, inventory.ProxyStatus{Running: true})); got != "Commands: Stop the proxy\u2026" {
		t.Error(got)
	}
	// a long list says how many there are, and each row has its place
	var many []repos.Repo
	for i := range 7 {
		many = append(many, repos.Repo{Name: fmt.Sprintf("svc-%d", i), Path: fmt.Sprintf("/svc-%d", i)})
	}
	groups := paletteOf("svc", nil, many, inventory.ProxyStatus{})
	if got := saysPalette(groups); got != "Repositories (4 of 7): svc-0 </svc-0>, svc-1 </svc-1>, svc-2 </svc-2>, svc-3 </svc-3>" {
		t.Error(got)
	}
	n := 0
	for _, g := range paletteOf("a", paletteEnv(), paletteScan(), inventory.ProxyStatus{}) {
		for _, r := range g.Rows {
			if r.N != n {
				t.Errorf("%s is %d, want %d", r.Name, r.N, n)
			}
			n++
		}
	}
	if n < 10 {
		t.Errorf("only %d rows", n)
	}
}

func TestNameRank(t *testing.T) {
	for name, want := range map[string]int{"invoices": 0, "feature/invoices": 1, "old-invoices": 1, "reinvoices": 2, "reinvoices/invoices": 1, "main": 3, "": 3} {
		if got := nameRank(name, []string{"other", "invo"}); got != want {
			t.Errorf("%s: %d, want %d", name, got, want)
		}
	}
}

// The trunk of a repository has the name of the repository in the title, because there are many
// with the name main.
func TestPaletteNamesTheTrunk(t *testing.T) {
	only := paletteEnv()[:0:0]
	for _, b := range paletteEnv() {
		if b.Project == "sf-web" {
			only = append(only, b)
		}
	}
	groups := paletteOf("main", only, nil, inventory.ProxyStatus{})
	if len(groups) != 2 || groups[1].Title != "On web main" {
		t.Error(saysPalette(groups))
	}
}

// Nothing can run while its branch goes, or without Docker. The row says why.
func TestPaletteSaysWhyNot(t *testing.T) {
	b := paletteEnv()[1]
	b.View.Blocked = "Docker does not answer"
	for _, r := range actionRows(b) {
		if r.Action != "" && r.Off != "Docker does not answer" || r.Action == "" && r.Off != "" {
			t.Errorf("%s: %q", r.Name, r.Off)
		}
	}
	asleep := branchRow{Instance: inventory.Instance{Project: "sf-z", View: inventory.View{State: inventory.ViewSleeping, Actions: []inventory.Action{{ID: inventory.ActWake, Label: "Wake", URL: "http://z.localhost/"}}}}}
	if r := actionRows(asleep)[0]; r.Name != "Wake" || r.App != "http://z.localhost/" || r.Action != "" {
		t.Errorf("a visit wakes it: %+v", r)
	}
	asleep.View.Blocked = "Docker does not answer"
	if r := actionRows(asleep)[0]; r.App != "" || r.Action != "wake" || r.Off == "" {
		t.Errorf("nothing wakes it now: %+v", r)
	}
	local := branchRow{Instance: inventory.Instance{Project: "sf-l", View: inventory.View{Actions: []inventory.Action{{ID: inventory.ActRestart, Label: "Restart web", Service: "host:web"}}}}}
	if r := actionRows(local)[1]; r.Name != "Restart web" || r.Note != "" || r.Service != "host:web" {
		t.Errorf("a restart of one app: %+v", r)
	}
}

// Each row is an option of the list and the control of its action, with what the code of the
// page looks for. What comes from outside is text.
func TestPaletteMarkup(t *testing.T) {
	html := func(groups []paletteGroup, text string) string {
		t.Helper()
		var b bytes.Buffer
		if err := indexTemplate.ExecuteTemplate(&b, "palette", map[string]any{"Text": text, "Groups": groups}); err != nil {
			t.Fatal(err)
		}
		return icons.ReplaceAllString(b.String(), "")
	}
	open := ` role="option" id="palette-0" tabindex="-1" aria-selected="false" data-key="palette/open"`
	env := paletteEnv()[1]
	for what, c := range map[string]struct {
		row  paletteRow
		want []string
	}{
		"an environment": {paletteRow{Env: &env, Name: "<b>", Mono: true, Note: "web", Href: "#environment/sf-inv", App: "http://web-invoices.localhost"},
			[]string{`<a class="palette-row"` + open + ` href="#environment/sf-inv" data-app="http://web-invoices.localhost">`, `<span class="palette-node fork-1 node-on" aria-hidden="true"></span>`, `<span class="palette-name mono" title="&lt;b&gt;">&lt;b&gt;</span> <span class="palette-note">web</span>`, `<span class="state state-ok">Running</span>`, `<kbd class="palette-enter" aria-hidden="true">enter</kbd></a>`}},
		"a branch without one": {paletteRow{Node: true, Name: "x", Word: "Start", Start: &paletteStart{Repo: "/a b", Branch: "x", Path: "/a b/x", Name: "x"}},
			[]string{`<button type="button" class="palette-row"` + open + ` data-start-branch="/a b" data-branch="x" data-path="/a b/x" data-name="x">`, `<span class="palette-node node-none" aria-hidden="true"></span>`, `<span class="palette-word">Start</span>`}},
		"no branch chosen":   {paletteRow{Icon: "plus", Name: "Start a branch\u2026", Start: &paletteStart{}}, []string{open + ` data-start-branch="">`}},
		"a set up":           {paletteRow{Node: true, Name: "x", Setup: `/a"b`}, []string{open + ` data-setup="/a&#34;b">`}},
		"an app":             {paletteRow{Icon: "open", Name: "Open the app", App: "http://a.localhost/x"}, []string{`<a class="palette-row"` + open + ` href="http://a.localhost/x" target="_blank" rel="noopener">`}},
		"an action":          {paletteRow{Icon: "restart", Name: "Restart", Action: "restart", Project: "sf-a", Service: "host:web"}, []string{open + ` data-action="restart" data-project="sf-a" data-service="host:web">`}},
		"one that asks":      {paletteRow{Icon: "stop", Name: "Stop the proxy", Action: "proxy-down", Ask: "proxy"}, []string{open + ` data-ask="proxy" data-action="proxy-down">`}},
		"one that is off":    {paletteRow{Icon: "stop", Name: "Stop", Note: "Keeps its data", Action: "down", Project: "sf-a", Off: "Docker <away>"}, []string{` data-project="sf-a" disabled title="Docker &lt;away&gt;">`, `<span class="palette-note">Docker &lt;away&gt;</span>`}},
		"a database":         {paletteRow{Icon: "copy", Name: "Copy", Copy: "postgres://a:<password>@h/d", Project: "sf-a", Service: "db"}, []string{open + ` data-copy="postgres://a:&lt;password&gt;@h/d" data-copy-kind="database_url" data-copy-project="sf-a" data-copy-service="db">`}},
		"a place":            {paletteRow{Icon: "disk", Name: "Disk", Goto: "disk"}, []string{open + ` data-goto="disk">`}},
		"a theme":            {paletteRow{Icon: "sun", Name: "Light theme", Theme: "light"}, []string{open + ` data-theme-to="light">`}},
		"a scan":             {paletteRow{Icon: "refresh", Name: "Rescan", Rescan: true}, []string{open + ` data-rescan>`}},
		"a page of its own":  {paletteRow{Icon: "repo", Name: "web", Href: string(repoAt("/a b/web"))}, []string{` href="#project/web?path=%2Fa&#43;b%2Fweb">`}},
		"not a real address": {paletteRow{Icon: "open", Name: "x", App: "javascript:alert(1)"}, []string{`href="#ZgotmplZ"`}},
	} {
		got := html([]paletteGroup{{Title: "Some <one>", Rows: []paletteRow{c.row}, Found: 3}}, "")
		lacks(t, what, got, append(c.want, `<div role="group" aria-labelledby="palette-g0"><p class="palette-label" id="palette-g0">Some &lt;one&gt; <span>1 of 3</span></p>`)...)
	}
	if got := html([]paletteGroup{{Title: "All", Rows: []paletteRow{{Name: "x"}}, Found: 1}}, ""); !strings.Contains(got, `id="palette-g0">All</p>`) {
		t.Errorf("all of them are there:\n%s", got)
	}
	if got := html(nil, "<x>"); got != `<p class="palette-none">Nothing here has &ldquo;&lt;x&gt;&rdquo;. You can search for a branch, a repository, a port or an action.</p>` {
		t.Error(got)
	}
}

// The page has the field and the dialog, with the keys of its system.
func TestPaletteOnThePage(t *testing.T) {
	for system, keys := range map[string][2]string{"macOS": {"Meta&#43;K", "&#8984; K"}, "Windows": {"Control&#43;K", "Ctrl K"}, "": {"Control&#43;K", "Ctrl K"}} {
		onSystem(t, system)
		var b bytes.Buffer
		if err := indexTemplate.Execute(&b, pageView{}); err != nil {
			t.Fatal(err)
		}
		page := icons.ReplaceAllString(b.String(), "")
		lacks(t, system, strings.ReplaceAll(page, `aria-keyshortcuts="Meta+K"`, `aria-keyshortcuts="Meta&#43;K"`), `<kbd aria-hidden="true">`+keys[1]+`</kbd></button>`, `<dialog id="palette" class="modal palette" aria-label="Search or run a command">`,
			`<input id="palette-text" type="text" role="combobox" aria-label="Search or run a command" aria-expanded="true" aria-controls="palette-list" aria-autocomplete="list"`, `<div id="palette-list" class="palette-list" role="listbox"`, `<script src="/static/palette.js"></script>`)
		if want := `aria-keyshortcuts="` + strings.ReplaceAll(keys[0], "&#43;", "+") + `"`; !strings.Contains(page, want) {
			t.Errorf("%s: no %s", system, want)
		}
	}
}

// A person types, so the answer does not wait for a look at Docker or for a scan. It takes the
// last one while the next is on its way, but not one that is old.
func TestPaletteDoesNotWait(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	s, err := New(t.TempDir(), t.TempDir(), "test", 55518)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	find := func(text string) (string, bool) {
		done := make(chan string, 1)
		go func() {
			req := httptest.NewRequest("GET", "/fragments/palette?q="+url.QueryEscape(text), nil)
			req.Host = "127.0.0.1:55518"
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
				t.Errorf("%d %v", rec.Code, rec.Header())
			}
			done <- rec.Body.String()
		}()
		select {
		case html := <-done:
			return html, true
		case <-time.After(2 * time.Second):
			return "", false
		}
	}
	pending := make(chan struct{})
	s.repos.res, s.repos.scanning = &repos.Result{Repos: paletteScan()}, true // a scan that does not end
	s.cache.last = inventory.Inventory{Docker: inventory.DockerStatus{Reachable: true}, Instances: []inventory.Instance{inst("web", "sf-inv", "feature/invoices", "running", false, time.Now())}}
	s.cache.readAt, s.cache.pending = time.Now(), pending // and so does the look at Docker
	html, ok := find(" invoice ")
	if !ok {
		t.Fatal("it waits")
	}
	if strings.Contains(html, "Looking") || strings.Count(html, `role="option"`) < 4 {
		t.Error(html)
	}
	lacks(t, "what it knows", html, `href="#environment/sf-inv"`, `data-start-branch="/src/web" data-branch="invoice-tax"`)
	s.cache.mu.Lock()
	s.cache.readAt = time.Now().Add(-time.Minute)
	s.cache.mu.Unlock()
	got := make(chan bool, 1)
	go func() { _, ok := find("invoice"); got <- ok }()
	time.Sleep(100 * time.Millisecond)
	select {
	case <-got:
		t.Error("it is a minute old: the page did not look for a while")
	default:
	}
	s.cache.mu.Lock()
	s.cache.pending = nil
	s.cache.mu.Unlock()
	close(pending)
	if !<-got {
		t.Error("the next look is there, and it still waits")
	}
}

// The port in the row is the one of the copied address.
func TestURLPort(t *testing.T) {
	for url, want := range map[string]string{
		"postgres://app:<password>@127.0.0.1:27452/app": ":27452", "redis://127.0.0.1:27453": ":27453", "mongodb://root:a:1@[::1]:9/x": ":9", "mysql://root:<password>@db": "", "mysql://db/x:80": "", "": "",
	} {
		got := ""
		if m := urlPort.FindStringSubmatch(url); m != nil {
			got = m[1]
		}
		if got != want {
			t.Errorf("%s: %q, want %q", url, got, want)
		}
	}
}
