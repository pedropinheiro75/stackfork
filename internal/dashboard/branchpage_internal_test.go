package dashboard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/runs"
)

// madeRun is a run as runs.List reads it. steps are "id state" with, for a step
// that failed, its exit code.
func madeRun(id int, trigger, command, outcome string, steps ...string) *runs.Run {
	start := time.Now().Add(-2 * time.Hour)
	r := &runs.Run{ID: id, Trigger: trigger, Command: command, Outcome: outcome, Mode: "container", StartedAt: start}
	if outcome == runs.Succeeded || outcome == runs.Failed {
		r.EndedAt, r.DurationMS = start.Add(41*time.Second), 41000
	}
	for _, s := range steps {
		var name, state string
		code := -1
		fmt.Sscanf(s, "%s %s %d", &name, &state, &code) //nolint:errcheck // the code is optional
		st := &runs.Step{ID: name, Text: "run " + name, State: state}
		if state != runs.Pending && state != runs.Skipped {
			st.Log, st.StartedAt, st.EndedAt, st.DurationMS = "log", start, r.EndedAt, 1200
		}
		if state == runs.Failed && outcome == runs.Interrupted {
			st.Reason = "interrupted"
		}
		if code >= 0 {
			st.ExitCode = &code
		}
		r.Steps = append(r.Steps, st)
	}
	return r
}

// branchHTML is one tab of the page of an instance, without its icons. The tab
// "run 1" is the second run of the list.
func branchHTML(t *testing.T, tab string, in inventory.Instance, list ...*runs.Run) string {
	t.Helper()
	p := branchPage{branchRow: branchRow{Instance: in, Commands: cliCommands(in)}, Tab: tab, Mode: "container", Runs: runRows(list), Vars: varServices(in, []string{"a/b c", "app", "db"}, []string{"web"})}
	if at, ok := strings.CutPrefix(tab, "run "); ok {
		i, _ := strconv.Atoi(at)
		p.Tab, p.Run = "run", &p.Runs[i]
	}
	var buf bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&buf, "branch-parts", p); err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(icons.ReplaceAllString(buf.String(), ""), in.Project, "P")
}

func lacks(t *testing.T, what, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s: the page lacks %q\n%s", what, w, got)
		}
	}
}

// The head has the state of the rule and its actions: the first one filled, the
// others as icons. Every state that a row can have also has a page.
func TestBranchPageHead(t *testing.T) {
	app := []inventory.AppLink{{Label: "App", Source: "entry", Running: true, URL: "http://x.localhost"}}
	for name, c := range map[string]struct {
		in   inventory.Instance
		want []string
	}{
		"running": {runInst(nil, func(i *inventory.Instance) { i.State, i.Apps = "running", app }), []string{
			`<a class="btn btn-primary" href="http://x.localhost" target="_blank" rel="noopener" data-key="P/open">Open App</a>`,
			`class="icon-btn icon-btn-line" data-action="restart" data-project="P" data-key="P/restart" aria-label="Restart acme-web feature-login"`,
			`class="icon-btn icon-btn-line" data-action="down"`, `node-on`, `data-branch="feature-login"`}},
		"partial": {runInst(nil, func(i *inventory.Instance) {
			i.State, i.Apps, i.Services = "partial", app, []inventory.Service{{Name: "db", State: "exited"}}
		}), []string{`class="btn btn-primary" data-action="up" data-project="P" data-key="P/up"`, `>Start</button>`, `<a class="icon-btn icon-btn-line" href="http://x.localhost"`, `<span class="bp-note">db is down</span>`}},
		"sleeping":               {runInst(nil, func(i *inventory.Instance) { i.Sleeping, i.IdleMinutes, i.WakeURL = true, 30, "http://x" }), []string{`<a class="btn btn-primary" href="http://x"`, `>Wake</a>`, `node-sleep`, `Sleep when idle</dt><dd>after 30 min</dd>`}},
		"sleeping without wake":  {runInst(nil, func(i *inventory.Instance) { i.Sleeping, i.IdleMinutes = true, 30 }), []string{`after 30 min</dd>`}},
		"stopped":                {runInst(nil, nil), []string{`class="btn btn-primary" data-action="up"`, `aria-checked="false"`, `data-action="idle-on"`, "No start is recorded. The next one shows here with its steps."}},
		"awake, with auto sleep": {runInst(nil, func(i *inventory.Instance) { i.State, i.Apps, i.IdleMinutes = "running", app, 30 }), []string{`aria-checked="true"`, `data-action="idle-off"`}},
		"starting":               {runInst(&inventory.LastRun{ID: 3, Command: "start-env", Outcome: "running", Step: "seed", StepN: 3, StepTotal: 6}, nil), []string{`<a class="icon-btn icon-btn-line" href="#environment/P/runs/3"`, "step 3 of 6"}},
		"a folder that is gone": {runInst(nil, func(i *inventory.Instance) { i.State, i.Services = inventory.StateMissingCheckout, nil }), []string{
			`data-run="stackfork gc"`, ">Clean up</button>", "Its services are not known: its folder is gone.", "No start is recorded.</p>", "Mode</dt><dd>container</dd></div><div><dt>Worktree</dt>"}},
		"a failed run": {runInst(&inventory.LastRun{ID: 4, Command: "start-env", Trigger: "dashboard", Outcome: "failed", FailedStep: "app", Tail: "boom"}, nil), []string{
			`data-notice="run"`, `href="#environment/P/runs/4/app"`, `<span class="state state-failed">Start failed</span>`}},
	} {
		lacks(t, name, branchHTML(t, "overview", c.in), c.want...)
	}
	// the way to its repository, when its record says which one that is
	of := func(repo, root string) string {
		return branchHTML(t, "overview", runInst(nil, func(i *inventory.Instance) { i.App, i.Repo, i.Root = "acme web", repo, root }))
	}
	lacks(t, "its repository", of("/src/acme web", "/w/one"), `<a href="#project/acme%20web?path=%2Fsrc%2Facme&#43;web" data-key="P/crumb/repo">acme web</a>`, `tabindex="-1" data-key="P/name" title="/w/one">`)
	if got := of("", ""); strings.Contains(got, "crumb/repo") || !strings.Contains(got, "<span>acme web</span>") {
		t.Errorf("a record without a folder:\n%s", got)
	}
	// a branch that sleeps must wake before its auto sleep can change
	if got := branchHTML(t, "overview", runInst(nil, func(i *inventory.Instance) { i.Sleeping, i.IdleMinutes = true, 30 })); strings.Contains(got, `role="switch"`) {
		t.Errorf("a switch that stackfork refuses:\n%s", got)
	}
	key := regexp.MustCompile(` (?:data-key|id)="([^"]*)"`)
	for _, c := range rowCases {
		seen, got := map[string]bool{}, branchHTML(t, "overview", c.inst, madeRun(1, "cli", "up", runs.Succeeded, "up succeeded"))
		asksFirst(t, c.name, got)
		for _, m := range key.FindAllStringSubmatch(got, -1) {
			if seen[m[1]] {
				t.Errorf("%s: two elements are %s", c.name, m[1])
			}
			seen[m[1]] = true
		}
	}
}

// Every command that a button of a branch runs says which environment it is for,
// in the list and on the page: `stackfork restart db` has no name in it.
func TestCommandsNameTheirEnvironment(t *testing.T) {
	in := runInst(&inventory.LastRun{ID: 4, Command: "up", Outcome: "failed", FailedStep: "seed", Retry: "stackfork --instance P up"}, func(i *inventory.Instance) {
		i.State, i.Warnings = "running", []string{"db unhealthy - try `stackfork restart db`"}
		i.SeedCommand, i.SeedDone, i.SeedForce, i.SeedRun = "stackfork --instance P seed", "stackfork --instance P seed --done", "stackfork --instance P seed --force", 4
		i.OneOffLeftover, i.OneOffCleanup = 1, "docker rm sf-a-1-app-run-1"
	})
	gone := runInst(nil, func(i *inventory.Instance) { i.State = inventory.StateMissingCheckout })
	var list bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&list, "branch-row", branchRow{Instance: in, Commands: cliCommands(in)}); err != nil {
		t.Fatal(err)
	}
	tag := regexp.MustCompile(`<(/?)([a-z0-9]+)((?:[^>"]|"[^"]*")*?)(/?)>`)
	own := regexp.MustCompile(` data-project="([^"]*)"`)
	for name, html := range map[string]string{
		"list": list.String(), "overview": branchHTML(t, "overview", in), "gone": branchHTML(t, "overview", gone), "run": branchHTML(t, "run 0", in, madeRun(4, "cli", "up", runs.Failed, "seed failed 1")),
	} {
		var open []string // the environment that each open element names
		commands := 0
		for _, m := range tag.FindAllStringSubmatch(html, -1) {
			if m[1] == "/" {
				open = open[:len(open)-1]
				continue
			}
			project := ""
			if p := own.FindStringSubmatch(m[3]); p != nil {
				project = p[1]
			} else if len(open) > 0 {
				project = open[len(open)-1]
			}
			if strings.Contains(m[3], ` data-run="`) {
				commands++
				if project != in.Project && project != "P" {
					t.Errorf("%s: no environment for %s", name, m[0])
				}
			}
			if m[4] == "" && m[2] != "hr" && m[2] != "br" && m[2] != "input" {
				open = append(open, project)
			}
		}
		if commands == 0 || len(open) != 0 {
			t.Errorf("%s: %d commands, %d open elements", name, commands, len(open))
		}
	}
}

// A run says what it did, who asked for it, how it ended and which steps it took.
func TestBranchRuns(t *testing.T) {
	live := madeRun(4, "live", "live", runs.Failed, "sync succeeded", "migrate failed 1", "seed pending")
	live.Cause = &runs.Cause{Upstream: &runs.CauseUpstream{Ref: "origin/main", Commits: 2}}
	list := []*runs.Run{
		madeRun(6, "dashboard", "start-env", runs.Running, "up succeeded", "seed running", "migrate pending"),
		madeRun(5, "dashboard", "env", runs.Succeeded, "env succeeded"), live,
		madeRun(3, "resume", "up", runs.Succeeded, "up succeeded"),
		madeRun(2, "cli", "up", runs.Interrupted, "prepare skipped", "up failed"),
	}
	got := branchHTML(t, "runs", runInst(nil, nil), list...)
	lacks(t, "runs", got, `>Runs <span class="tab-n">5</span></a>`, `aria-current="page">Runs`,
		`data-runs-filter="all" data-key="P/runs/filter/all" aria-pressed="true">All<span class="pill-n">5</span>`, `>Starts<span class="pill-n">3</span>`, `>Live<span class="pill-n">1</span>`, `>Failed<span class="pill-n">2</span>`,
		`<tr data-kind="start"><th scope="row"><a class="mono" href="#environment/P/runs/6"`, `<tr data-kind="live" data-bad="1">`, `<tr data-kind="start" data-bad="1">`,
		`>Start</span><span class="bp-note">from the dashboard</span>`, `>Live run</span><span class="bp-note">for 2 commits from origin/main</span>`, `>Resume</span><span class="bp-note">after Docker came back</span>`, `>Start</span><span class="bp-note">from the terminal</span>`,
		">Step 2 of 3</span>", ">Failed at migrate</span>", ">Interrupted at up</span>", `<td class="runs-took">41 s</td>`, ">2 h ago</td>",
		`<li data-node="done" title="sync: Succeeded"><span class="sr-only">sync: Succeeded</span></li><li data-node="failed" title="migrate: Exit 1"><span class="sr-only">migrate: Exit 1</span></li><li data-node="open" title="seed: Not reached">`,
		`<li data-node="open" title="prepare: Skipped">`, `<li data-node="stopped" title="up: Interrupted">`, `<li data-node="busy" title="seed: Running">`, `<li data-node="open" title="migrate: Waiting">`,
		`<td class="runs-took"><span data-since="`+fmt.Sprint(list[0].StartedAt.UnixMilli())+`"></span></td>`)
	lacks(t, "no runs", branchHTML(t, "runs", runInst(nil, nil)), "No runs yet.")
	if got := branchHTML(t, "runs", runInst(nil, nil), list[1]); strings.Contains(got, ">Live<") || strings.Contains(got, ">Starts<") {
		t.Errorf("a filter without a run:\n%s", got)
	}

	// The last start on the overview is the newest run that started it. A run that
	// died does not say how long it took.
	for i, want := range []string{`run 6, for <span data-since=`, "run 3, Resume, 2 h ago, 41 s</span>", "run 3, Resume,", "run 3, Resume,", "run 2, 2 h ago</span>"} {
		lacks(t, "last start", branchHTML(t, "overview", runInst(nil, nil), list[i:]...), want)
	}
}

// The logs have a pill for each service, local apps with their own sign. A name can
// have every letter that an address must not have.
func TestBranchLogs(t *testing.T) {
	in := runInst(nil, func(i *inventory.Instance) {
		i.Services = []inventory.Service{{Name: "db"}, {Name: "host:web", Label: "web", Host: &inventory.HostInfo{}}, {Name: "a/b c"}}
	})
	got := branchHTML(t, "logs", in)
	lacks(t, "logs", got, `<a href="#environment/P/logs" data-key="P/tab/logs" aria-current="page">Logs</a>`,
		`<a class="pill" href="#environment/P/logs" data-log-of="" data-key="P/logs/all">All <span class="pill-n"></span></a>`,
		`<a class="pill" href="#environment/P/logs/db" data-log-of="db" data-key="P/logs/of/db">db <span class="pill-n"></span></a>`,
		`href="#environment/P/logs/host%3aweb" data-log-of="host:web" data-key="P/logs/of/host:web">web <span`, `href="#environment/P/logs/a%2fb%20c"`)
	if strings.Contains(got, "branch-services") {
		t.Errorf("only the parts of the tab:\n%s", got)
	}
}

// The variables have the services too, by the name that their API has, with the tile that
// the page draws in each row.
func TestBranchVariables(t *testing.T) {
	in := runInst(nil, func(i *inventory.Instance) {
		i.EnvOverrides = 3
		i.Services = []inventory.Service{{Name: "app", Kind: "node", State: "running"}, {Name: "db", Kind: "postgres", State: "exited"}, {Name: "web", Kind: "nginx", State: "paused"},
			{Name: "host:web", Label: "web", Kind: "host", State: "starting", Host: &inventory.HostInfo{}}, {Name: "a/b c", Kind: ""}}
	})
	// A container and a local app with one name: a save acts on one of them, by the mode.
	if got := fmt.Sprint(varServices(in, []string{"app", "db", "web"}, []string{"never-ran"})); got != "[{app node true} {db postgres false} {never-ran host false} {web nginx true}]" {
		t.Error(got)
	}
	in.Services[3].State = "exited"
	if got := fmt.Sprint(varServices(in, []string{"app"}, []string{"web"})); got != "[{app node true} {web host false}]" {
		t.Error(got)
	}
	in.Services[3].State = "starting"
	got := branchHTML(t, "variables", in)
	tile := func(kind string) string {
		return `<template><span class="tile" data-kind="` + kind + `"><span class="service-logo" data-kind="` + kind + `"></span></span></template>`
	}
	lacks(t, "variables", strings.ReplaceAll(got, "data-key", "id"), `<a href="#environment/P/variables" id="P/tab/variables" aria-current="page">Variables <span class="tab-n">3</span><span class="tab-unsaved" data-unsaved="P" title="Not saved" hidden>`,
		`<a class="pill" href="#environment/P/variables" data-var-of="" id="P/variables/all">All <span class="pill-n"></span></a>`,
		`<a class="pill" href="#environment/P/variables/app" data-var-of="app" data-runs="1" id="P/variables/of/app">app <span class="pill-n"></span>`+tile("node")+`</a>`,
		`data-var-of="db" id="P/variables/of/db">db <span class="pill-n"></span>`+tile("postgres"),
		`data-var-of="web" data-runs="1" id="P/variables/of/web">`, `<template><span class="tile" data-kind="host"></span></template>`, `href="#environment/P/variables/a%2fb%20c"`)
	if strings.Contains(got, "host:web") || strings.Count(got, `data-var-of="web"`) != 1 || strings.Contains(got, "nginx") {
		t.Errorf("a local app stands in for the container of its name:\n%s", got)
	}
	if got := branchHTML(t, "overview", runInst(nil, nil)); !strings.Contains(got, `data-key="P/tab/variables">Variables<span class="tab-unsaved"`) {
		t.Errorf("no count without a change:\n%s", got)
	}
}

// The page of a run has its steps, what to do about it and the runs before it.
func TestBranchRun(t *testing.T) {
	seed := func(i *inventory.Instance) {
		i.SeedCommand, i.SeedDone, i.SeedRun, i.SeedStep = "stackfork --instance P seed", "stackfork --instance P seed --done", 9, "seed"
	}
	failed := madeRun(9, "dashboard", "start-env", runs.Failed, "up succeeded", "seed failed 127", "migrate pending")
	older := []*runs.Run{madeRun(8, "cli", "up", runs.Succeeded, "up succeeded"), madeRun(7, "cli", "up", runs.Failed, "up failed 1"), madeRun(6, "cli", "up", runs.Succeeded), madeRun(5, "cli", "up", runs.Succeeded)}
	list := append([]*runs.Run{failed}, older...)
	got := branchHTML(t, "run 0", runInst(nil, seed), list...)
	lacks(t, "a failed run", got, `<h1 class="bp-name" tabindex="-1" data-key="P/name">Run 9</h1>`, "Failed at seed", "Start from the dashboard, 2 h ago", `<a href="#environment/P/runs" data-key="P/crumb/runs">Runs</a>`,
		`data-run="stackfork --instance P seed" data-key="P/run/seed"`, ">Retry seed</button>", ">Mark as seeded</button>",
		`<li class="run-step" data-node="failed" data-step="seed">`, `data-toggle-step data-key="P/run/9/seed" aria-expanded="false" aria-controls="step-seed"`, ">Exit 127</span>", "Exit 127 means that a command was not found.",
		`<li class="run-step" data-node="open" data-step="migrate" data-last="1">`, ">Not reached</span>",
		`href="#environment/P/runs/8" data-key="P/before/8">run 8</a>`, `href="#environment/P/runs/6"`)
	why := madeRun(9, "dashboard", "start-env", runs.Failed, "up succeeded", "seed skipped", "migrate failed")
	why.Steps[1].Reason = "the plan is not trusted here"
	lacks(t, "a skipped step", branchHTML(t, "run 0", runInst(nil, nil), why), `<p class="run-why bp-note">the plan is not trusted here</p>`, `<span class="sr-only">Succeeded</span><span class="run-took">`)
	if strings.Contains(got, "runs/5") || strings.Contains(got, `data-key="P/run/9/migrate"`) || strings.Contains(got, "nav class=\"tabs\"") {
		t.Errorf("three runs before it, no log for a step that did not run, no tabs:\n%s", got)
	}
	// Each run offers what is about it: a start that failed after the seed did not
	// make the seed run 10, and run 7 is long over.
	list = append([]*runs.Run{madeRun(10, "cli", "up", runs.Failed, "up failed 1")}, list...)
	in := runInst(&inventory.LastRun{ID: 10, Command: "up", Trigger: "cli", Outcome: "failed", FailedStep: "up", Retry: "stackfork --root /r start-env"}, seed)
	for at, want := range []string{"run/retry", "run/seeddone run/seed", "", ""} {
		var got []string
		for _, m := range regexp.MustCompile(`data-key="P/(run/[a-z]+)"`).FindAllStringSubmatch(branchHTML(t, fmt.Sprint("run ", at), in, list...), -1) {
			got = append(got, m[1])
		}
		if strings.Join(got, " ") != want {
			t.Errorf("run %d offers %v, want %s", list[at].ID, got, want)
		}
	}
}

func TestStepHints(t *testing.T) {
	for code, want := range map[int]string{1: "", 126: "cannot be executed", 127: "not found", 137: "was killed"} {
		if got := (runStep{Step: &runs.Step{ExitCode: &code}}).Hint(); want == "" && got != "" || !strings.Contains(got, want) {
			t.Errorf("%d: %q", code, got)
		}
	}
	if got := (runStep{Step: &runs.Step{}}).Hint(); got != "" {
		t.Errorf("no code: %q", got)
	}
}

// Who asked for a run, for each cause and trigger that a run can have.
func TestRunFrom(t *testing.T) {
	for want, r := range map[string]*runs.Run{
		"after #42 was merged":             {Trigger: "live", Cause: &runs.Cause{Cleanup: &runs.CauseCleanup{Branch: "fix/a", PR: 42}}},
		"after fix/a was merged":           {Trigger: "live", Cause: &runs.Cause{Cleanup: &runs.CauseCleanup{Branch: "fix/a"}}},
		"for 1 commit from origin/main":    {Trigger: "live", Cause: &runs.Cause{Upstream: &runs.CauseUpstream{Ref: "origin/main", Commits: 1}}},
		"after the startup plan changed":   {Trigger: "live", Cause: &runs.Cause{PlanChanged: []string{"seed"}}},
		"from live mode":                   {Trigger: "live"},
		"after a service it needs stopped": {Trigger: "cascade"},
		"after the proxy changed":          {Trigger: "proxy", Command: "proxy up"},
		"from the terminal":                {Trigger: "cli"},
	} {
		if got := (runRow{Run: r}).From(); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
	if r := (runRow{Run: &runs.Run{Trigger: "proxy", Command: "proxy up"}}); r.Verb() != "Restart" || r.Kind() != "" {
		t.Errorf("the proxy restarts the local apps, it does not start the branch: %s %q", r.Verb(), r.Kind())
	}
}

// The page asks for one environment, and gets the samples of its repository even
// when no scan folder has it. Two worktrees at one commit have the same name.
func TestResourcesOfOneEnvironment(t *testing.T) {
	s := resourcesServer(t)
	for i := range s.cache.last.Instances {
		s.cache.last.Instances[i].Repo = map[string]string{"sf-a": "/r/acme", "sf-b": "/r/acme", "sf-other": "/r/other"}[s.cache.last.Instances[i].Project]
	}
	s.repos.res.Repos = nil
	get := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/api/project/resources?range=1h&"+query, nil)
		req.Host = "127.0.0.1:55512"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return rec
	}
	for i := range s.cache.last.Instances {
		s.cache.last.Instances[i].Branch = "detached-1a2b3c4"
	}
	var got struct {
		Services []struct{ Project, Service string }
		Series   []struct{ Project string }
		Disk     []struct{ Project string }
	}
	rec := get("project=sf-b")
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var names []string
	for _, sv := range got.Services {
		names = append(names, sv.Project+"/"+sv.Service)
	}
	if s := strings.Join(names, " "); s != "sf-a/app sf-a/db sf-b/db sf-b/web" || len(got.Series) != 4 || got.Series[3].Project != "sf-b" || len(got.Disk) != 2 || got.Disk[1].Project != "sf-b" {
		t.Errorf("%s %+v", s, got)
	}
	if rec := get("project=sf-none"); rec.Code != 404 {
		t.Errorf("an unknown environment: %d", rec.Code)
	}
}
