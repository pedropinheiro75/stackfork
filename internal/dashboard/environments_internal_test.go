package dashboard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
)

func inst(app, project, branch, state string, main bool, used time.Time) inventory.Instance {
	i := inventory.Instance{
		Project: project, App: app, Branch: branch, State: state, IsMain: main, Used: used,
		Root: "/src/" + app, Repo: "/src/" + app, RelRoot: "main checkout", Lane: 1,
	}
	if main {
		i.Lane = 0
	}
	return decided(i)
}

// decided gives an instance made by hand the view that Collect gives a real one.
func decided(i inventory.Instance) inventory.Instance {
	i.View = inventory.Decide(i, inventory.Facts{Docker: inventory.DockerStatus{Reachable: true}, Now: time.Now()})
	return i
}

func with(i inventory.Instance, f func(*inventory.Instance)) inventory.Instance {
	f(&i)
	return decided(i)
}

func branchesOf(rows []branchRow) string {
	var out []string
	for _, r := range rows {
		s := r.Branch
		if r.Last {
			s += "."
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

// Repositories with something on come first, then the newest activity, then the
// name. In one, the trunk is first and what rests is last.
func TestTreeOrder(t *testing.T) {
	now := time.Now()
	trees := buildTrees([]inventory.Instance{
		inst("notes-cli", "sf-n1", "main", "stopped", true, now.Add(-time.Hour)),
		inst("acme-web", "sf-a1", "fix/invoices", "stopped", false, now),
		inst("acme-web", "sf-a2", "main", "stopped", true, now.Add(-2*time.Hour)),
		inst("acme-web", "sf-a3", "feature/login", "partial", false, now.Add(-3*time.Hour)),
		with(inst("acme-web", "sf-a4", "spike/search", "stopped", false, now), func(i *inventory.Instance) { i.Sleeping, i.IdleMinutes = true, 30 }),
		inst("acme-web", "sf-a5", "old/gone", "missing-checkout", false, now),
		inst("acme-web", "sf-a6", "docs/a", "running", false, now),
		inst("billing-api", "sf-b1", "main", "running", true, now.Add(-24*time.Hour)),
		inst("aaa", "sf-z1", "main", "stopped", true, now.Add(-time.Hour)),
	}, map[string]chipView{"/src/billing-api": {Class: "ok", Label: "Live"}})
	var apps []string
	for i, r := range trees {
		apps = append(apps, r.App)
		if r.Rank != i {
			t.Errorf("%s has rank %d at %d", r.App, r.Rank, i)
		}
	}
	if got := strings.Join(apps, " "); got != "acme-web billing-api aaa notes-cli" {
		t.Fatalf("repositories: %s", got)
	}
	if got := branchesOf(trees[0].Rows); got != "main docs/a feature/login spike/search old/gone fix/invoices." {
		t.Errorf("branches: %s", got)
	}
	if trees[0].Live != nil || trees[1].Live == nil {
		t.Error("only billing-api has live mode on")
	}
	if trees[0].Used != now.UnixMilli() {
		t.Error("the activity of a repository is the newest of its branches")
	}
}

// Two repositories with one name stay apart, and a worktree outside its
// repository still belongs to it.
func TestTreesAreRepositories(t *testing.T) {
	now := time.Now()
	at := func(repo, root, branch string) inventory.Instance {
		return with(inst("api", "sf-"+repo+branch, branch, "running", root == repo, now), func(i *inventory.Instance) { i.Repo, i.Root = repo, root })
	}
	trees := buildTrees([]inventory.Instance{
		at("/work/api", "/elsewhere/api-login", "fix/login"), at("/work/api", "/work/api", "main"), at("/home/api", "/home/api", "main"),
	}, nil)
	if len(trees) != 2 || trees[0].App != "api" || trees[0].Root != "/home/api" || trees[1].Root != "/work/api" || branchesOf(trees[1].Rows) != "main fix/login." {
		t.Fatalf("%+v", trees)
	}
	if row := rowHTML(t, trees[1].Rows[1].Instance); !strings.Contains(row, `data-repo-action="reset" data-repo="/work/api" data-path="/elsewhere/api-login"`) {
		t.Errorf("Reset must name the repository:\n%s", row)
	}
	var page bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&page, "tree-list", pageView{Total: 3, Repos: trees}); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(` (?:data-key|id)="([^"]*)"`).FindAllStringSubmatch(page.String(), -1) {
		if seen[m[1]] {
			t.Errorf("two elements are %s", m[1])
		}
		seen[m[1]] = true
	}
}

// A record that cannot be read has no branch and no folder. It shows with the
// name of its project, and two of them are not one repository.
func TestUnreadableRecordsKeepTheirNames(t *testing.T) {
	var list []inventory.Instance
	for _, project := range []string{"sf-one-0123456789ab", "sf-two-0123456789ab"} {
		list = append(list, decided(inventory.Instance{Project: project, State: inventory.StateUnknown}))
	}
	var got []string
	for _, r := range dataOf(pageOf(inventory.Inventory{Instances: list}, nil)).Repos {
		for _, b := range r.Branches {
			got = append(got, r.Name+": "+b.Branch+" "+b.View.Label)
		}
	}
	if s := strings.Join(got, ", "); s != "one: sf-one-0123456789ab Unknown, two: sf-two-0123456789ab Unknown" {
		t.Error(s)
	}
}

// Four stopped branches or more share one line. A branch that asks for
// something never hides there.
func TestStoppedBranchesFold(t *testing.T) {
	now := time.Now()
	list := func(stopped int, more ...inventory.Instance) []inventory.Instance {
		out := append([]inventory.Instance{inst("acme", "sf-m", "main", "stopped", true, now)}, more...)
		for i := range stopped {
			out = append(out, inst("acme", fmt.Sprintf("sf-%d", i), fmt.Sprintf("b%d", i), "stopped", false, now))
		}
		return out
	}
	if r := buildTrees(list(3), nil)[0]; len(r.Folded) != 0 || branchesOf(r.Rows) != "main b0 b1 b2." {
		t.Errorf("three: %s | %s", branchesOf(r.Rows), branchesOf(r.Folded))
	}
	seed := with(inst("acme", "sf-seed", "z-seed", "stopped", false, now), func(i *inventory.Instance) { i.SeedCommand = "stackfork seed" })
	merged := with(inst("acme", "sf-pr", "a-merged", "stopped", false, now), func(i *inventory.Instance) { i.Cleanup = &inventory.CleanupNote{Title: "PR merged"} })
	r := buildTrees(list(5, seed, merged), nil)[0]
	if branchesOf(r.Rows) != "main a-merged z-seed" || branchesOf(r.Folded) != "b0 b1 b2 b3 b4." {
		t.Errorf("five: %s | %s", branchesOf(r.Rows), branchesOf(r.Folded))
	}
	if got := r.FoldedNames(); got != "b0, b1, b2 and 2 more" {
		t.Errorf("names: %s", got)
	}
}

func TestTreeSummary(t *testing.T) {
	now := time.Now()
	at := func(state string) inventory.Instance { return inst("acme", "sf-"+state, state, state, false, now) }
	asleep := with(at("stopped"), func(i *inventory.Instance) { i.Sleeping, i.IdleMinutes = true, 30 })
	starting := with(at("stopped"), func(i *inventory.Instance) { i.LastRun = &inventory.LastRun{Command: "up", Outcome: "running"} })
	for _, c := range []struct {
		list []inventory.Instance
		want string
	}{
		{[]inventory.Instance{at("running")}, "Running"},
		{[]inventory.Instance{starting}, "Starting"},
		{[]inventory.Instance{at("running"), at("partial"), at("stopped")}, "1 of 3 running"},
		{[]inventory.Instance{at("partial"), asleep, at("stopped")}, "1 partial, 1 sleeping"},
		{[]inventory.Instance{at("stopped"), at("missing-branch")}, "Stopped"},
	} {
		if got := buildTrees(c.list, nil)[0].Summary; got != c.want {
			t.Errorf("%q, want %q", got, c.want)
		}
	}
}

// A pill per state that a branch has, in one order, and the problems at the end.
func TestPagePills(t *testing.T) {
	now := time.Now()
	at := func(state string, f func(*inventory.Instance)) inventory.Instance {
		return with(inst("acme", "sf-"+state, state, state, false, now), f)
	}
	p := pageOf(inventory.Inventory{Instances: []inventory.Instance{
		at("missing-checkout", func(*inventory.Instance) {}), at("missing-branch", func(*inventory.Instance) {}),
		at("stopped", func(*inventory.Instance) {}), at("stopped", func(i *inventory.Instance) { i.Sleeping, i.IdleMinutes = true, 30 }),
		at("stopped", func(i *inventory.Instance) { i.LastRun = &inventory.LastRun{Command: "up", Outcome: "running"} }),
		at("partial", func(*inventory.Instance) {}), at("running", func(i *inventory.Instance) { i.SeedCommand = "stackfork seed" }), at("running", func(*inventory.Instance) {}),
	}}, nil)
	var got []string
	for _, f := range p.Pills {
		got = append(got, fmt.Sprintf("%s %d %s", f.Label, f.N, f.Dot))
	}
	if s := strings.Join(got, ", "); s != "Running 2 ok, Partial 1 attention, In progress 1 busy, Sleeping 1 off, Stopped 1 stopped, Missing 2 failed" {
		t.Error(s)
	}
	if p.Total != 8 || p.Running != 2 || p.Problems != 1 {
		t.Errorf("%d branches, %d running, %d problems", p.Total, p.Running, p.Problems)
	}
}

// The row shows the actions of the rule. The menu has the ones without a button,
// and on a phone the ones that lose theirs.
func TestRowButtons(t *testing.T) {
	app := []inventory.AppLink{{Label: "App", Source: "entry", Running: true, URL: "http://x.localhost"}}
	for name, c := range map[string]struct {
		in            inventory.Instance
		buttons, menu string
	}{
		"running":     {runInst(nil, func(i *inventory.Instance) { i.State, i.Apps = "running", app }), "open restart down", "down- restart-"},
		"no address":  {runInst(nil, func(i *inventory.Instance) { i.State = "running" }), "restart down", "down-"},
		"partial":     {runInst(nil, func(i *inventory.Instance) { i.State, i.Apps = "partial", app }), "Start open down", "open- down- restart"},
		"stopped":     {runInst(nil, nil), "Start", ""},
		"sleeping":    {runInst(nil, func(i *inventory.Instance) { i.Sleeping, i.IdleMinutes, i.WakeURL = true, 30, "http://x" }), "Wake", "up down"},
		"in progress": {runInst(&inventory.LastRun{ID: 1, Command: "up", Outcome: "running"}, nil), "run", ""},
	} {
		b := branchRow{Instance: c.in}
		var buttons, menu []string
		for _, r := range b.Buttons() {
			s := r.ID
			if r.Word {
				s = r.Label
			}
			buttons = append(buttons, s)
		}
		for _, a := range b.MenuActions() {
			s := a.ID
			if a.Narrow {
				s += "-"
			}
			menu = append(menu, s)
		}
		if got := strings.Join(buttons, " "); got != c.buttons {
			t.Errorf("%s: buttons %q, want %q", name, got, c.buttons)
		}
		if got := strings.Join(menu, " "); got != c.menu {
			t.Errorf("%s: menu %q, want %q", name, got, c.menu)
		}
	}
}

func TestRowTexts(t *testing.T) {
	for memory, want := range map[string]string{"": "—", "0 MiB": "0 MB", "612 MiB": "612 MB", "1536 MiB": "1.5 GB"} {
		if got := (branchRow{Instance: inventory.Instance{Memory: memory}}).MemoryText(); got != want {
			t.Errorf("memory %q: %q, want %q", memory, got, want)
		}
	}
	for _, c := range []struct {
		in   inventory.Instance
		want address
	}{
		{runInst(nil, func(i *inventory.Instance) {
			i.State, i.Apps = "running", []inventory.AppLink{{Label: "App", Source: "entry", Running: true, URL: "http://x.localhost:26607/app/"}}
		}), address{"x.localhost:26607/app", "http://x.localhost:26607/app/"}},
		{runInst(nil, func(i *inventory.Instance) { i.WakeURL, i.Hostname = "http://x.localhost:26607", "x.localhost" }), address{Text: "x.localhost:26607"}},
		{runInst(nil, func(i *inventory.Instance) { i.Hostname = "x.localhost" }), address{Text: "x.localhost"}},
		{runInst(nil, func(i *inventory.Instance) { i.RelRoot = "" }), address{Text: "/src/acme-web/.worktrees/feature-login"}},
	} {
		if got := (branchRow{Instance: c.in}).Address(); got != c.want {
			t.Errorf("%+v, want %+v", got, c.want)
		}
	}
	for e, want := range map[inventory.Endpoint]string{
		{URL: "http://127.0.0.1:3000"}: ":3000", {URL: "http://x.localhost:80/app"}: ":80/app", {URL: "127.0.0.1:5432"}: ":5432", {URL: "http://x.localhost"}: "x.localhost",
		{URL: "http://x.localhost:26607", Proxied: true}: "proxy :26607", {URL: "http://x.localhost", Proxied: true}: "proxy",
	} {
		if got := portText(e); got != want {
			t.Errorf("port of %+v: %q, want %q", e, got, want)
		}
	}
	names := map[string]string{}
	for _, s := range []string{"/src/acme-api", "/src/acme+api", "/src/acme/api", "/src/acme_api", "/src/acme_2b_api", `C:\\src\\acme`, "é", ""} {
		if id := domID(s); names[id] != "" || strings.ContainsAny(id, " /\\+\"") {
			t.Errorf("%q and %q have the id %q", s, names[id], id)
		} else {
			names[id] = s
		}
	}
	if got := endOf("line 1\n  boom  \n\n"); got != "boom" {
		t.Errorf("last line: %q", got)
	}
	if got := string(withCode("try `a <b>` & go")); got != "try <code>a &lt;b&gt;</code> &amp; go" {
		t.Errorf("code: %s", got)
	}
}

// A service has its own ports. The address that the proxy gives it shows when the
// row of the branch has another one, such as an app that lives at /app.
func TestServicePorts(t *testing.T) {
	ports := func(state, entry string) string {
		b := branchRow{Instance: runInst(nil, func(i *inventory.Instance) {
			i.State = "running"
			i.Apps = []inventory.AppLink{{Label: "App", Source: "entry", Running: true, URL: entry}}
			i.Services = []inventory.Service{{Name: "web", State: state, Endpoints: []inventory.Endpoint{
				{Scheme: "http", URL: "http://127.0.0.1:20001", Known: true}, {Scheme: "http", URL: "http://x.localhost:26607", Known: true, Proxied: true},
			}}}
		})}
		var out []string
		for _, e := range serviceOf(b, b.Services[0]).Ports() {
			out = append(out, portText(e))
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct{ state, entry, want string }{
		{"running", "http://x.localhost:26607", ":20001"}, {"running", "http://x.localhost:26607/", ":20001"},
		{"running", "http://x.localhost:26607/app", ":20001 proxy :26607"}, {"exited", "http://x.localhost:26607/app", ":20001"},
	} {
		if got := ports(c.state, c.entry); got != c.want {
			t.Errorf("%+v: %q", c, got)
		}
	}
}

// Beside its name a service says what it runs on. The image of a built one has a name that
// only stackfork needs. On the page of a branch two columns have the memory and the CPU.
func TestWhatAServiceRunsOn(t *testing.T) {
	said := regexp.MustCompile(`<span class="svc-image mono"(?: title="([^"]*)")?>([^<]*)</span>`)
	host := &inventory.HostInfo{PID: 42, Measured: true, RSSBytes: 55 << 20, StartedAt: time.Now().Add(-8 * time.Minute).UTC().Format(time.RFC3339)}
	for _, c := range []struct {
		s    inventory.Service
		want string
	}{
		{inventory.Service{Name: "app", State: "running", Image: "sf-web-app:dev", Base: "node:22"}, "node:22 (Built from the Dockerfile, on node:22) | node:22 (Built from the Dockerfile, on node:22)"},
		{inventory.Service{Name: "app", State: "running", Image: "sf-web-app:dev"}, "sf-web-app:dev (sf-web-app:dev) | sf-web-app:dev (sf-web-app:dev)"},
		{inventory.Service{Name: "db", State: "running", Kind: "postgres", Image: "postgres:17"}, "postgres:17 (postgres:17) | postgres:17 (postgres:17)"},
		{inventory.Service{Name: "app", State: inventory.ServiceOptional, Image: "sf-web-app:dev", Base: "node:22"}, "not started (optional) () | not started (optional) ()"},
		{inventory.Service{Name: "host:app", Label: "app", Kind: "host", State: "running", Host: host, Meta: "pid 42 · 55 MB · 0% CPU · up 8m"}, "pid 42 · 55 MB · 0% CPU · up 8m (pid 42 · 55 MB · 0% CPU · up 8m) | pid 42 · up 8m (pid 42 · up 8m)"},
		{inventory.Service{Name: "host:app", Label: "app", Kind: "host", State: "exited", Host: &inventory.HostInfo{}, Meta: "exited 1"}, "exited 1 (exited 1) | exited 1 (exited 1)"},
	} {
		var got []string
		for _, use := range []bool{false, true} {
			var b bytes.Buffer
			if err := indexTemplate.ExecuteTemplate(&b, "service-row", serviceRow{Project: "p", Service: c.s, Use: use}); err != nil {
				t.Fatal(err)
			}
			for _, m := range said.FindAllStringSubmatch(b.String(), -1) {
				got = append(got, m[2]+" ("+m[1]+")")
			}
			if tile := `<span class="tile" data-kind="` + c.s.Logo() + `">`; !strings.Contains(b.String(), tile) {
				t.Errorf("%s has no %s", c.s.Name, tile)
			}
		}
		if strings.Join(got, " | ") != c.want {
			t.Errorf("%s %s: %q, want %q", c.s.Name, c.s.State, got, c.want)
		}
	}
}

// A service that the project builds has the picture of what it runs on wherever one shows,
// and a database that it builds is still a database.
func TestABuiltServiceHasItsLogo(t *testing.T) {
	in := inventory.Instance{Project: "sf-a", Services: []inventory.Service{{Name: "db", State: "running", Image: "sf-a-db:dev", Base: "postgres:17", Volumes: []inventory.VolumeMount{{Name: "pgdata"}}}}}
	if tiles := (branchRow{Instance: in}).Tiles(); len(tiles) != 1 || tiles[0].Kind != "postgres" {
		t.Errorf("tiles: %+v", tiles)
	}
	if v := varServices(in, []string{"db"}, nil); len(v) != 1 || v[0].Kind != "postgres" {
		t.Errorf("variables: %+v", v)
	}
	if rows := volumeRows(in, []string{"sf-a_uploads", "sf-a_pgdata"}); len(rows) != 2 || rows[0].Name != "Database" || rows[0].What != "sf-a_pgdata" || rows[1].Name != "Volume" {
		t.Errorf("volumes: %+v", rows)
	}
}

// Four services fit in a row. Local apps share one tile. A finished job, a
// service that this mode leaves out and an optional one stay in the open list.
func TestRowTiles(t *testing.T) {
	b := branchRow{Instance: inventory.Instance{Services: []inventory.Service{
		{Name: "a", Kind: "node", State: "running"}, {Name: "b", State: "exited"}, {Name: "c", State: "starting"}, {Name: "d", State: "running"}, {Name: "e", State: "running"},
		{Name: "migrate", State: "exited", Finished: true}, {Name: "app", State: "stopped", LeftOut: true}, {Name: "mail", State: inventory.ServiceOptional},
		{Name: "host:web", Label: "web", State: "exited", Host: &inventory.HostInfo{}}, {Name: "host:api", Label: "api", State: "running", Host: &inventory.HostInfo{}},
		{Name: "host:lint", Label: "lint", State: "finished", Host: &inventory.HostInfo{}},
	}}}
	var got []string
	for _, x := range b.FirstTiles() {
		got = append(got, fmt.Sprintf("%s %t", x.Title, x.Off))
	}
	if s := strings.Join(got, ", "); s != "a: Running false, b: Stopped true, c: Starting… false, d: Running false" || b.MoreTiles() != 1 {
		t.Errorf("%s and %d more", s, b.MoreTiles())
	}
	if h := b.HostTile(); h == nil || h.N != 2 || h.Off || h.Title != "2 local apps: web, api" {
		t.Errorf("%+v", h)
	}
	if h := (branchRow{Instance: inventory.Instance{Services: b.Services[:3]}}).HostTile(); h != nil {
		t.Errorf("no local app, %+v", h)
	}
}

// The first page and the fragment draw the same parts, so the first poll writes
// nothing over what a person already opened.
func TestFragmentHasThePartsOfThePage(t *testing.T) {
	p := pageOf(inventory.Inventory{
		Docker: inventory.DockerStatus{Reachable: true}, Proxy: inventory.ProxyStatus{Running: true, Port: 28080},
		Instances: []inventory.Instance{inst("acme", "sf-1", "main", "running", true, time.Now()), inst("acme", "sf-2", "fix/login", "stopped", false, time.Now())},
	}, nil)
	var page, parts bytes.Buffer
	if err := indexTemplate.Execute(&page, p); err != nil {
		t.Fatal(err)
	}
	if err := indexTemplate.ExecuteTemplate(&parts, "parts", p); err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, part := range strings.Split(parts.String(), `<div data-part="`)[1:] {
		id, html, _ := strings.Cut(part, `">`)
		html = strings.TrimSuffix(html, "</div>")
		if ids[id] = true; !regexp.MustCompile(`id="` + id + `"[^>]*>` + regexp.QuoteMeta(html) + `</`).MatchString(page.String()) {
			t.Errorf("the page does not have the part %s as\n%s", id, html)
		}
	}
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for id := range ids {
		if !strings.Contains(string(js), `"`+id+`"`) {
			t.Errorf("app.js does not start from the part %s", id)
		}
	}
	if len(ids) != 11 {
		t.Errorf("parts: %v", ids)
	}
}

// The menu of the Mac gets the tree of the page as data. Its tests read the same
// file (desktop/macos/Tests/StackforkTests), so that the two sides agree.
func TestTreeAsData(t *testing.T) {
	var list []inventory.Instance
	add := func(app, branch, state string, lane int, f func(*inventory.Instance)) {
		used := time.Unix(int64(100-len(list)), 0) // the first one is the newest
		list = append(list, with(inst(app, "sf-"+app+"-"+strings.ReplaceAll(branch, "/", "-"), branch, state, lane == 0, used), func(i *inventory.Instance) {
			i.Lane = lane
			if state == "running" {
				i.Apps = []inventory.AppLink{{Label: "App", Source: "entry", Running: true, URL: "http://" + app + ".localhost:8088/"}}
			}
			if f != nil {
				f(i)
			}
		}))
	}
	add("acme-web", "main", "running", 0, nil)
	add("acme-web", "feature/checkout-with-a-very-long-branch-name", "partial", 1, func(i *inventory.Instance) {
		i.Services = []inventory.Service{{Name: "db", State: "exited"}, {Name: "web", State: "running"}}
	})
	add("acme-web", "fix/login", "running", 2, func(i *inventory.Instance) { i.SeedCommand = "npm run seed" })
	add("acme-web", "fix/upload", "partial", 3, func(i *inventory.Instance) {
		i.LastRun = &inventory.LastRun{ID: 7, Command: "up", Outcome: "running", Step: "migrate", StepN: 3, StepTotal: 5}
	})
	add("acme-web", "spike/search", "stopped", 4, func(i *inventory.Instance) {
		i.Sleeping, i.IdleMinutes, i.WakeURL = true, 30, "http://acme-web-spike-search.localhost:8088/"
	})
	add("acme-api", "main", "running", 0, nil)
	for i := range 4 {
		add("acme-api", fmt.Sprintf("chore/upgrade-%d", i+1), "stopped", i+1, nil)
	}
	add("notes", "main", "stopped", 0, nil)
	d := dataOf(pageOf(inventory.Inventory{Instances: list, Docker: inventory.DockerStatus{Reachable: true}, Proxy: inventory.ProxyStatus{Running: true, Port: 8088}}, nil))
	got, err := json.MarshalIndent(d, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if want, err := os.ReadFile("testdata/environments.fixture.json"); err != nil || string(want) != string(got)+"\n" {
		t.Errorf("testdata/environments.fixture.json (%v) should be:\n%s", err, got)
	}

	// no trunk and nothing that runs: the one line of the fold is all there is
	if r := dataOf(pageOf(inventory.Inventory{Instances: list[6:10]}, nil)).Repos[0]; r.Branches == nil || len(r.Branches) != 0 || len(r.Folded) != 4 {
		t.Errorf("only folded branches: %+v", r)
	}
	if d := dataOf(pageOf(inventory.Inventory{Docker: inventory.DockerStatus{Deferred: true}}, nil)); d.Docker != "idle" || d.ProxyPort != 0 || d.Repos == nil {
		t.Errorf("nothing runs: %+v", d)
	}
	if d := dataOf(pageOf(inventory.Inventory{}, nil)); d.Docker != "silent" {
		t.Errorf("Docker does not answer: %+v", d)
	}
}

// What the engine card, its popover and the status bar say.
func TestEngineParts(t *testing.T) {
	one := []inventory.Instance{inst("acme", "sf-1", "main", "running", true, time.Now())}
	for name, c := range map[string]struct {
		p    pageView
		want []string
		not  []string
	}{
		"running": {pageOf(inventory.Inventory{Docker: inventory.DockerStatus{Reachable: true}, Proxy: inventory.ProxyStatus{Running: true, Port: 28080}, Instances: one}, nil),
			[]string{"Docker running", "1 of 1 running", ":28080", `role="switch" aria-checked="true" aria-labelledby="proxy-switch-label"`, `data-ask="proxy" data-action="proxy-down"`, "Proxy :28080", `data-state="ok"`},
			[]string{"Try again", "Proxy stopped"}},
		"idle": {pageOf(inventory.Inventory{Docker: inventory.DockerStatus{Deferred: true}, Instances: one}, nil),
			[]string{"Docker idle", "Measures are paused", "nothing asks it", "Proxy stopped", `data-action="proxy-up"`}, []string{"Try again", "does not answer", `data-ask="proxy"`}},
		"silent": {pageOf(inventory.Inventory{Docker: inventory.DockerStatus{}, Instances: one}, nil),
			[]string{"Not answering", "Docker does not answer", "last known state", "data-docker-retry", `data-state="failed"`}, []string{"Docker running"}},
		"loading": {pageView{Loading: true, Docker: inventory.DockerStatus{Reachable: true}},
			[]string{"Checking Docker", "Checking the proxy", "Reading Docker", `class="skeleton"`, " disabled"}, []string{"none yet", "Docker running", "Run every branch"}},
		"empty": {pageOf(inventory.Inventory{Docker: inventory.DockerStatus{Reachable: true}}, nil), []string{"none yet", "Run every branch at once", "data-first-folder"}, []string{`class="pill"`, "skeleton"}},
	} {
		var buf bytes.Buffer
		if err := indexTemplate.ExecuteTemplate(&buf, "parts", c.p); err != nil {
			t.Fatal(err)
		}
		for _, w := range c.want {
			if !strings.Contains(buf.String(), w) {
				t.Errorf("%s: no %q in\n%s", name, w, buf.String())
			}
		}
		for _, n := range c.not {
			if strings.Contains(buf.String(), n) {
				t.Errorf("%s: %q in\n%s", name, n, buf.String())
			}
		}
	}
}

// Every icon that the page, its fragments and the scripts name is on the sheet.
func TestIconsAreOnTheSheet(t *testing.T) {
	var page bytes.Buffer
	var all []inventory.Instance
	for i, c := range rowCases {
		c.inst.Project = fmt.Sprintf("sf-%d", i)
		all = append(all, c.inst)
	}
	if err := indexTemplate.Execute(&page, pageOf(inventory.Inventory{Instances: all, Docker: inventory.DockerStatus{Reachable: true}}, nil)); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, m := range regexp.MustCompile(`<use href="#([a-z-]+)"`).FindAllStringSubmatch(page.String(), -1) {
		names[m[1]] = true
	}
	scripts, _ := filepath.Glob("static/*.js")
	for _, f := range scripts {
		js, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range regexp.MustCompile(`\bicon\("([a-z-]+)"\)`).FindAllStringSubmatch(string(js), -1) {
			names["i-"+m[1]] = true
		}
	}
	if len(names) < 30 {
		t.Fatalf("only %d icons found", len(names))
	}
	for n := range names {
		if !strings.Contains(page.String(), `<symbol id="`+n+`"`) {
			t.Errorf("no symbol %s", n)
		}
	}
}
