package dashboard

import (
	"bytes"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// aProc is a local app of a branch. ago is when it started, and for one that is over also
// when it ended.
func aProc(name, state string, now time.Time, ago time.Duration, h inventory.HostInfo, meta ...string) inventory.Service {
	h.StartedAt = now.Add(-ago).UTC().Format(time.RFC3339)
	if state != "running" && state != "starting" {
		h.ExitedAt = h.StartedAt
	} else if h.PID == 0 {
		h.PID = 4242
	}
	h.ID = "run of " + name
	s := inventory.Service{Name: "host:" + name, Label: name, Kind: "host", State: state, Host: &h, Meta: strings.Join(meta, "")}
	if h.Listening {
		s.Endpoints = []inventory.Endpoint{{Scheme: "http", URL: fmt.Sprintf("http://x.localhost:%d", h.Port), Container: h.Port, Known: true}}
	}
	return s
}

// branchWith is a branch with these services.
func branchWith(in inventory.Instance, services ...inventory.Service) inventory.Instance {
	in.Services = services
	return in
}

// procText is the list as a person reads it, one line for each app.
func procText(p procPage) string {
	b := []string{fmt.Sprintf("%d of %d run", p.Running, p.Total), p.Use}
	for _, g := range p.Groups {
		b = append(b, fmt.Sprintf("%s %d:", g.Label, len(g.Rows)))
		for _, r := range g.Rows {
			var ports []string
			for _, e := range r.Ports() {
				ports = append(ports, portText(e))
			}
			b = append(b, strings.Join(strings.Fields(fmt.Sprintf("  %s [%s: %s] %s %s %s | %s %s %s | %v", r.Name(), r.State.Class, r.State.Label, strings.Join(ports, " "), r.QuietPort(), r.Branch.Name(), r.PID(), r.CPU(), r.Memory(), r.Word)), " "))
		}
	}
	return strings.Join(b, "\n")
}

func TestProcessesOf(t *testing.T) {
	now := time.Date(2026, 12, 26, 11, 30, 0, 0, time.Local)
	code := func(n int) *int { return &n }
	db := inventory.Service{Name: "db", State: "running", Kind: "postgres"}
	insts := []inventory.Instance{
		branchWith(inst("acme-api", "sf-1", "main", "running", true, now), db,
			aProc("db", "exited", now, 20*time.Minute, inventory.HostInfo{Port: 5432, Listened: true, ExitCode: code(1)}),
			aProc("odd", "exited", now, time.Hour, inventory.HostInfo{}, "exited (details unknown)"),
			aProc("web", "running", now, 26*time.Minute, inventory.HostInfo{Port: 3000, Listening: true, Listened: true, Measured: true, RSSBytes: 187 << 20, CPUPercent: 4.21}),
			aProc("api", "starting", now, 2*time.Second, inventory.HostInfo{Port: 3001}),
			aProc("stuck", "running", now, 3*time.Hour, inventory.HostInfo{Port: 3002, Listened: true, Measured: true, RSSBytes: 900 << 20, CPUPercent: 95})),
		branchWith(inst("acme-api", "sf-2", "chore/vite", "stopped", false, now),
			aProc("web", "exited", now, 28*time.Minute, inventory.HostInfo{Port: 3000, Listened: true, ExitCode: code(1)}),
			aProc("api", "exited", now, 26*time.Hour, inventory.HostInfo{Port: 3001, Listened: true, ExitCode: code(0), StoppedByPerson: true}, "exited 0"),
			aProc("worker", "exited", now, 5*time.Minute, inventory.HostInfo{Listened: true, ExitCode: code(143), StoppedByCascade: true}),
			aProc("codegen", "finished", now, 49*time.Minute, inventory.HostInfo{ExitCode: code(0)}),
			aProc("lint", "exited", now, 2*time.Hour, inventory.HostInfo{Port: 3003, ExitCode: code(2)}),
			aProc("lost", "exited", now, time.Hour, inventory.HostInfo{Listened: true})),
		with(inst("acme-api", "sf-3", "gone", inventory.StateMissingCheckout, false, now), func(i *inventory.Instance) {
			i.Stray = []inventory.Service{aProc("web", "running", now, 3*time.Hour, inventory.HostInfo{Port: 3005, Listened: true}),
				aProc("api", "exited", now, 3*time.Hour, inventory.HostInfo{Listened: true, ExitCode: code(1)})}
		}),
	}
	want := `4 of 13 run
2 apps use 1.1 GB of memory and 99.2 % of one core. Each number adds up the process tree of the app.
Running 3:
web [ok: Running, 26 min] :3000 acme-api main | 4242 4.2 % 187 MB | false
api [busy: Starting…] :3001 acme-api main | 4242 — — | false
web [ok: Running, 3 h] :3005 acme-api gone | 4242 — — | false
Problems 3:
stuck [attention: Does not answer] :3002 acme-api main | 4242 95.0 % 900 MB | true
web [failed: Exited 1 at 11:02] :3000 acme-api chore/vite | — — — | true
lost [failed: Ended at 10:30] acme-api chore/vite | — — — | true
Stopped 5:
db [off: Exited 1 at 11:10] :5432 acme-api main | — — — | false
odd [off: Ended at 10:30] acme-api main | — — — | false
api [off: Exited 1 at 08:30] acme-api gone | — — — | false
api [off: Stopped on Dec 25 at 09:30] :3001 acme-api chore/vite | — — — | false
worker [off: Stopped at 11:25] acme-api chore/vite | — — — | false
Finished 2:
codegen [off: Done at 10:41] acme-api chore/vite | — — — | false
lint [off: Exited 2 at 09:30] acme-api chore/vite | — — — | false`
	page := processesOf(buildTrees(insts, nil), now)
	if got := procText(page); got != want {
		t.Errorf("\n%s\nwant\n%s", got, want)
	}
	var why []string
	for _, r := range page.Groups[2].Rows {
		why = append(why, r.Name()+": "+r.State.Title)
	}
	if got := strings.Join(why, "\n"); got != `db: The container db does its work
odd: exited (details unknown)
api: Its branch or its folder is gone
api: exited 0
worker: Something that it needs stopped, so it stopped too` {
		t.Errorf("why they do not run:\n%s", got)
	}

	// a repository folds its stopped branches in Environments, and their apps are here
	var quiet []inventory.Instance
	for i := range 5 {
		name := fmt.Sprintf("old-%d", i)
		quiet = append(quiet, branchWith(inst("acme-api", "sf-"+name, name, "stopped", false, now), aProc("web", "exited", now, time.Hour, inventory.HostInfo{Listened: true, StoppedByPerson: true})))
	}
	if trees := buildTrees(quiet, nil); len(trees[0].Folded) == 0 || processesOf(trees, now).Total != 5 {
		t.Errorf("%d of 5 apps", processesOf(trees, now).Total)
	}

	// one app alone, and one that nobody measured
	insts = insts[:1]
	insts[0].Services = append(insts[0].Services[:1:1], insts[0].Services[3])
	if got := processesOf(buildTrees(insts, nil), now).Use; got != "1 app uses 187 MB of memory and 4.2 % of one core. Each number adds up the process tree of the app." {
		t.Errorf("%q", got)
	}
	insts[0].Services[1].Host.Measured = false
	if got := processesOf(buildTrees(insts, nil), now); got.Use != "" || got.Total != 1 {
		t.Errorf("%+v", got)
	}
	insts[0].Services = insts[0].Services[:1]
	if got := processesOf(buildTrees(insts, nil), now); got.Total != 0 || len(got.Groups) != 0 {
		t.Errorf("a container is no process of this machine: %+v", got)
	}

	for d, want := range map[time.Duration]string{24 * time.Hour: "1 d", 0: "0 s", 59 * time.Second: "59 s", time.Minute: "1 min", time.Hour: "1 h", 23*time.Hour + 59*time.Minute: "23 h", 49 * time.Hour: "2 d", -time.Second: "0 s"} {
		if got := lasts(d); got != want {
			t.Errorf("%s: %q, want %q", d, got, want)
		}
	}
	for n, want := range map[int64]string{0: "0 MB", 187<<20 + 600<<10: "188 MB", 1023 << 20: "1023 MB", 1 << 30: "1.0 GB", 5 << 29: "2.5 GB"} {
		if got := sizeText(n); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
}

// The page names the run of an app that it wants off the list. One with the same name can
// have come and gone since then, and Clear is only for a command that finished.
func TestARemovalIsAboutTheAppOnThePage(t *testing.T) {
	const ended = "1970-01-01T00:00:00Z"
	code := func(n int) *int { return &n }
	id := func(pid int) string { return fmt.Sprintf("%d %s", pid, ended) }
	for name, c := range map[string]struct {
		action, app string
		record      state.HostRecord
		gone        bool
	}{
		"clear a command":               {"host-clear", id(999991), state.HostRecord{ExitCode: code(0)}, true},
		"clear one that failed":         {"host-clear", id(999991), state.HostRecord{ExitCode: code(2)}, true},
		"clear the one before":          {"host-clear", id(999990), state.HostRecord{ExitCode: code(0)}, false},
		"clear without a name of a run": {"host-clear", "", state.HostRecord{ExitCode: code(0)}, false},
		"clear a server":                {"host-clear", id(999991), state.HostRecord{ExitCode: code(1), Listened: true}, false},
		"clear what a person stopped":   {"host-clear", id(999991), state.HostRecord{ExitCode: code(143), StoppedByPerson: true}, false},
		"clear what a cascade stopped":  {"host-clear", id(999991), state.HostRecord{ExitCode: code(0), StoppedByCascade: true}, false},
		"clear what nobody knows":       {"host-clear", id(999991), state.HostRecord{SupervisorPID: 5, ExitCode: code(0)}, false},
		"remove a server":               {"host-remove", id(999991), state.HostRecord{ExitCode: code(1), Listened: true}, true},
		"remove the one before":         {"host-remove", id(999990), state.HostRecord{ExitCode: code(1), Listened: true}, false},
		"remove by name, as a script":   {"host-remove", "", state.HostRecord{ExitCode: code(0)}, true},
	} {
		t.Run(name, func(t *testing.T) {
			s := silentDockerServer(t)
			dir, _, _, _, err := s.resolveInstance("sf-up")
			if err != nil {
				t.Fatal(err)
			}
			withApps(t, dir, map[string]state.HostProc{"job": {PID: 999991, StartedAt: ended, Cmdline: []string{"x"}}})
			c.record.Name = "job"
			if c.record.SupervisorPID == 0 {
				c.record.SupervisorPID = 999991
			}
			if err := state.WriteHostRecord(dir, c.record); err != nil {
				t.Fatal(err)
			}
			got := s.runAction(actionRequest{Action: c.action, Project: "sf-up", Service: "host:job", App: c.app})
			m, _ := state.ReadManifest(filepath.Join(dir, "manifest.json"))
			r, _ := state.ReadHostRecord(dir, "job")
			if got.OK != c.gone || (len(m.HostProcs) == 0) != c.gone || (r == nil) != c.gone {
				t.Errorf("%+v, entries %v, record %+v", got, m.HostProcs, r)
			}
			if !c.gone && got.Message != "job is not the one that the list had. Nothing changed" {
				t.Errorf("%q", got.Message)
			}
		})
	}
	s := silentDockerServer(t)
	if got := s.runAction(actionRequest{Action: "host-clear", Project: "sf-up", Service: "db", App: "x"}); got.OK || got.Message != "db is not a host app" {
		t.Errorf("%+v", got)
	}
}

func TestProcessesOnThePage(t *testing.T) {
	now := time.Now()
	code := 1
	web := aProc("web", "running", now, time.Hour, inventory.HostInfo{Port: 3000, Listening: true, Listened: true, Measured: true, RSSBytes: 187 << 20, CPUPercent: 4.2})
	web.ReloadLabel, web.ReloadHint = "hot reload", "It loads a change by itself"
	html := func(p pageView) string {
		t.Helper()
		var b bytes.Buffer
		if err := indexTemplate.ExecuteTemplate(&b, "parts", p); err != nil {
			t.Fatal(err)
		}
		_, got, _ := strings.Cut(icons.ReplaceAllString(b.String(), ""), `<div data-part="proc-pills">`)
		return got
	}
	in := branchWith(inst("acme-api", "sf-1", "chore/<b>", "running", true, now), web, aProc("api", "exited", now, time.Hour, inventory.HostInfo{Port: 3001, Listened: true, ExitCode: &code}),
		aProc("gen", "finished", now, time.Hour, inventory.HostInfo{ExitCode: new(int)}))
	in.Lane = 2
	got := html(pageOf(inventory.Inventory{Docker: inventory.DockerStatus{Reachable: true}, Instances: []inventory.Instance{in}}, nil))
	lacks(t, "a page with apps", got,
		`data-procs-filter="all" data-key="procs/filter/all" aria-pressed="true">All<span class="pill-n">3</span>`, `data-procs-filter="running"`, `<span class="led led-failed" aria-hidden="true"></span>Problems<span class="pill-n">1</span>`,
		`<section class="procs" data-group="running" aria-labelledby="procs-running">`, `data-procs-toggle="problems"`, `data-procs-clear`,
		`<article class="proc fork-2" data-project="sf-1" data-service="host:web" data-app="run of web" data-at="0" data-name="web acme-api chore/&lt;b&gt;" data-mem="196083712" data-cpu="4.2" aria-label="web of acme-api chore/&lt;b&gt;">`,
		`<span class="tag" title="It loads a change by itself">hot reload</span>`, `href="http://x.localhost:3000" target="_blank" rel="noopener"`, `<a class="mono" data-key="sf-1/service/host:web/branch" href="#environment/sf-1" title="chore/&lt;b&gt;">chore/&lt;b&gt;</a>`,
		`title="Nothing answers there now">:3001</span>`, `<button type="button" class="btn" data-action="service-start" data-project="sf-1" data-service="host:api" data-key="sf-1/service/host:api/start" aria-label="Start api">Start</button>`,
		`data-ask="stop" data-action="service-stop" data-project="sf-1" data-service="host:web"`, `data-key="sf-1/service/host:gen/menu/remove" data-action="host-remove" data-project="sf-1" data-service="host:gen" data-app="run of gen"`, `<div data-part="count-processes">1</div>`, `<div data-col="mem" class="proc-mem proc-nil">`, `<div data-col="pid" class="proc-pid proc-nil">`)
	pills, list, _ := strings.Cut(got, `<div data-part="proc-list">`)
	var order []string
	for _, m := range regexp.MustCompile(`data-procs-filter="([a-z]+)"`).FindAllStringSubmatch(pills, -1) {
		order = append(order, m[1])
	}
	if strings.Join(order, " ") != "all running finished problems" {
		t.Errorf("problems come last: %v", order)
	}
	seen := map[string]bool{}
	for _, m := range regexp.MustCompile(` (?:data-key|id)="([^"]*)"`).FindAllStringSubmatch(list, -1) {
		if seen[m[1]] {
			t.Errorf("two controls are %s", m[1])
		}
		seen[m[1]] = true
	}
	if n := strings.Count(list, "aria-label=\"Start api\""); n != 1 {
		t.Errorf("%d buttons start api", n)
	}

	// an app of a branch that is gone can only stop, and then leave the list
	stray := with(inst("acme-api", "sf-9", "old", inventory.StateMissingBranch, false, now), func(i *inventory.Instance) {
		i.Stray = []inventory.Service{web, aProc("api", "exited", now, time.Hour, inventory.HostInfo{Listened: true, ExitCode: &code})}
	})
	got = html(pageOf(inventory.Inventory{Docker: inventory.DockerStatus{Reachable: true}, Instances: []inventory.Instance{stray}}, nil))
	_, got, _ = strings.Cut(got, `<div data-part="proc-list">`)
	var does []string
	for _, m := range regexp.MustCompile(` data-key="sf-9/service/([^"]*)"`).FindAllStringSubmatch(got, -1) {
		does = append(does, m[1])
	}
	if want := "host:web/ep0 host:web/branch host:web/logs host:web/stop host:web/menu host:web/menu/logs host:web/menu/stop host:api/branch host:api/logs host:api/menu host:api/menu/logs host:api/menu/remove"; strings.Join(does, " ") != want {
		t.Errorf("what the apps of a branch that is gone can do:\n%s\nwant\n%s", strings.Join(does, " "), want)
	}

	none := html(pageOf(inventory.Inventory{Docker: inventory.DockerStatus{Reachable: true}, Instances: []inventory.Instance{inst("a", "sf-1", "main", "running", true, now)}}, nil))
	lacks(t, "a page without one", none, "No app runs on this machine", "Container mode", "Hybrid mode", `data-goto="repos"`, `data-copy="stackfork start-env --mode hybrid"`, `<div data-part="count-processes">0</div>`)
	if strings.Contains(none, "data-procs-filter") || strings.Contains(none, "procs-cols") {
		t.Errorf("nothing to filter:\n%s", none)
	}
	if got := html(pageView{Loading: true}); !strings.Contains(got, "skeleton") || strings.Contains(got, "No app runs") {
		t.Errorf("nobody knows yet:\n%s", got)
	}
}
