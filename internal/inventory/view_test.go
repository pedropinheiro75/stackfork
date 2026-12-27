package inventory

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// acts writes the actions of a view in order: "wake=Wake up=Start manually".
func acts(v View) string {
	var out []string
	for _, a := range v.Actions {
		out = append(out, a.ID+"="+a.Label)
	}
	return strings.Join(out, " | ")
}

// Every state, in the order in which the rule asks. The first match wins.
func TestDecide(t *testing.T) {
	now := time.Date(2026, 12, 25, 15, 0, 0, 0, time.Local)
	up, silent := Facts{Docker: DockerStatus{Reachable: true}, Now: now}, Facts{Now: now}
	db, web := Service{Name: "db", State: "running"}, Service{Name: "web", State: "running"}
	down := func(s Service) Service { s.State = "exited"; return s }
	app := func(name, st string, h HostInfo) Service {
		return Service{Name: HostPrefix + name, Label: name, Kind: "host", State: st, Host: &h}
	}
	code := func(n int) *int { return &n }
	apps := []AppLink{{Label: "App", URL: "http://web.localhost:3000", Running: true}}
	const wake = "http://web.localhost:8088"
	running := &LastRun{ID: 7, Command: "start-env", Outcome: "running", Step: "seed", StepN: 3, StepTotal: 6}
	with := func(f Facts, change func(*Facts)) Facts { change(&f); return f }

	const (
		all    = "open=Open App | down=Stop | restart=Restart"
		stay   = "down=Stop | restart=Restart"
		asleep = "up=Start manually | down=Stop and disable wake"
	)
	for _, c := range []struct {
		name  string
		inst  Instance
		facts Facts
		line  string
		tone  string
		live  bool
		acts  string
	}{
		{"it goes away, whatever else it is", Instance{State: StateRunning, Services: []Service{db, web}, LastRun: &LastRun{Outcome: "succeeded"}, Apps: apps}, with(up, func(f *Facts) { f.Doing = "Removing…" }),
			"removing", "busy", true, ""},
		{"it goes away and its folder is gone", Instance{State: StateMissingCheckout}, with(up, func(f *Facts) { f.Doing = "Removing…" }),
			"removing", "busy", false, ""},
		{"a reset has a run", Instance{State: StateStopped, LastRun: &LastRun{ID: 8, Command: "reset", Outcome: "running", Step: "down", StepN: 2, StepTotal: 5}}, with(up, func(f *Facts) { f.Doing = "Resetting…" }),
			"resetting (step 2 of 5)", "busy", false, "run=View run"},

		{"folder gone wins over a failed seed", Instance{State: StateMissingCheckout, SeedCommand: "x", Sleeping: true}, up,
			"checkout missing (its folder is gone; seed failed)", "failed", false, "clean=Clean up"},
		{"branch gone", Instance{State: StateMissingBranch}, up,
			"branch missing (the branch no longer exists)", "failed", false, "clean=Clean up"},

		{"a run offers no start and no stop", Instance{State: StatePartial, Services: []Service{down(db)}, LastRun: running, Apps: apps}, up,
			"starting (step 3 of 6)", "busy", true, "run=View run | open=Open App"},
		{"a run on a stopped branch", Instance{State: StateStopped, LastRun: &LastRun{Command: "reset", Outcome: "running"}, Apps: apps}, up,
			"resetting", "busy", false, "run=View run"},
		{"a run wins over a silent Docker", Instance{State: StateUnknown, Root: "/x", LastRun: running}, silent,
			"starting (step 3 of 6)", "busy", false, "run=View run"},

		{"record that cannot be read", Instance{State: StateUnknown}, up,
			"unknown (its record cannot be read)", "attention", false, ""},
		{"Docker silent, a person started it", Instance{State: StateUnknown, Root: "/x", WantRunning: true}, silent,
			"unknown (Docker does not answer)", "attention", true, ""},
		{"Docker silent, nobody started it", Instance{State: StateUnknown, Root: "/x"}, silent,
			"unknown (Docker does not answer)", "attention", false, ""},
		{"Docker silent, seen running", Instance{State: StateUnknown, Root: "/x"},
			with(silent, func(f *Facts) { f.Seen, f.SeenRunning = now.Add(-30*time.Minute), true }),
			"unknown (running at 14:30)", "attention", true, ""},
		{"Docker silent, seen stopped", Instance{State: StateUnknown, Root: "/x", WantRunning: true},
			with(silent, func(f *Facts) { f.Seen = now.Add(-30 * time.Minute) }),
			"unknown (stopped at 14:30)", "attention", false, ""},
		{"Docker silent since yesterday", Instance{State: StateUnknown, Root: "/x"},
			with(silent, func(f *Facts) { f.Seen, f.SeenRunning = now.Add(-24*time.Hour), true }),
			"unknown (running on Dec 24 at 15:00)", "attention", true, ""},
		{"Docker silent, a local app lives", Instance{State: StateUnknown, Root: "/x", Apps: apps,
			Services: []Service{{Name: "db", State: StateUnknown}, app("web", "running", HostInfo{Port: 3000, Listening: true})}}, silent,
			"unknown (web still runs)", "attention", true, "open=Open App"},

		{"going to sleep", Instance{State: StatePartial, Services: []Service{db, down(web)}, Apps: apps, IdlePending: true, PendingTarget: "exited", PendingUntil: now.Add(time.Second), WakeURL: wake}, up,
			"changing state (going to sleep)", "busy", true, "wake=Wake | down=Stop"},
		{"waking up without an address", Instance{State: StateStopped, IdlePending: true, PendingTarget: "running", PendingUntil: now.Add(time.Second)}, up,
			"changing state (waking up)", "busy", false, "down=Stop and disable wake"},
		{"older record", Instance{State: StateStopped, IdlePending: true, PendingUntil: now.Add(time.Second)}, up,
			"changing state (sleep or wake in progress)", "busy", false, "down=Stop and disable wake"},

		{"sleep not confirmed", Instance{State: StatePartial, Services: []Service{db, down(web)}, Apps: apps, IdlePending: true, PendingTarget: "exited", PendingUntil: now, WakeURL: wake}, up,
			"not confirmed (db still runs)", "attention", true, "wake=Wake | up=Start manually | down=Stop"},
		{"wake not confirmed", Instance{State: StatePartial, Services: []Service{db, down(web)}, IdlePending: true, PendingTarget: "running"}, up,
			"not confirmed (only db runs)", "attention", true, "up=Start manually | down=Stop"},
		{"nothing runs after a sleep that nobody confirmed", Instance{State: StateStopped, Services: []Service{down(db)}, IdlePending: true, WakeURL: wake}, up,
			"not confirmed (no service runs)", "attention", false, "wake=Wake | " + asleep},
		{"everything runs after a sleep that nobody confirmed", Instance{State: StateRunning, IdlePending: true, PendingTarget: "exited",
			Services: []Service{db, {Name: "tool", State: ServiceOptional}, {Name: "migrate", State: "exited", Finished: true}}}, up,
			"not confirmed (every service runs)", "attention", true, "up=Start manually | down=Stop"},

		{"one service down", Instance{State: StatePartial, Services: []Service{down(db), web}, Apps: apps}, up,
			"partial (db is down)", "attention", true, "up=Start | " + all},
		{"many things missing, two said", Instance{State: StatePartial, Services: []Service{
			{Name: "cache", State: "dead"}, down(db), {Name: "mail", State: StateNotStarted}, {Name: "queue", State: "restarting"}, {Name: "nginx", State: StateWaiting, WaitingFor: []string{"web"}}, web}}, up,
			"partial (cache, db and 1 more are down, queue keeps restarting)", "attention", true, "up=Start | " + stay},
		{"one waits", Instance{State: StatePartial, Services: []Service{{Name: "nginx", State: StateWaiting, WaitingFor: []string{"web"}}, web}}, up,
			"partial (nginx waits for web)", "attention", true, "up=Start | " + stay},
		{"a server ended by itself", Instance{State: StatePartial, Services: []Service{db, app("web", "exited", HostInfo{Port: 3000, Listened: true, ExitCode: code(1)})}}, up,
			"partial (web ended, exit 1)", "attention", true, "up=Start | " + stay},
		{"Start does not bring back a clean exit", Instance{State: StatePartial, Services: []Service{db, app("web", "exited", HostInfo{Port: 3000, Listened: true, ExitCode: code(0)})}}, up,
			"partial (web ended, exit 0)", "attention", true, "restart=Restart web | " + stay},
		{"a server does not answer", Instance{State: StatePartial, Services: []Service{db, app("web", "running", HostInfo{Port: 3000, Listened: true})}, Apps: apps}, up,
			"partial (web does not answer)", "attention", true, "restart=Restart web | " + all},
		{"Start comes first when it fixes something", Instance{State: StatePartial, Services: []Service{down(db), app("web", "running", HostInfo{Port: 3000, Listened: true})}}, up,
			"partial (db is down, web does not answer)", "attention", true, "up=Start | " + stay},

		{"a local app ended and the container of its name was never made", Instance{State: StatePartial,
			Services: []Service{db, {Name: "web", State: ServiceOptional}, app("web", "exited", HostInfo{Port: 3000, Listened: true})}}, up,
			"partial (web ended)", "attention", true, "up=Start | " + stay},
		{"the container of its name is the one that is down", Instance{State: StatePartial,
			Services: []Service{db, down(web), app("web", "exited", HostInfo{Port: 3000, Listened: true})}}, up,
			"partial (web is down)", "attention", true, "up=Start | " + stay},
		{"a snapshot that cannot be read", Instance{State: StatePartial, Services: []Service{app("web", "running", HostInfo{Port: 3000, Listening: true})}}, up,
			"partial (its services cannot be read)", "attention", true, "up=Start | " + stay},

		{"running", Instance{State: StateRunning, Services: []Service{db, web}, Apps: apps}, up,
			"running", "ok", true, all},
		{"running wins over an old sleep record", Instance{State: StateRunning, Services: []Service{db}, Sleeping: true}, up,
			"running", "ok", true, stay},
		{"unhealthy is said, the state stays", Instance{State: StateRunning, Services: []Service{{Name: "db", State: "running", Health: "unhealthy"}, web}}, up,
			"running (db is unhealthy)", "ok", true, stay},
		{"seed failed beside running", Instance{State: StateRunning, SeedCommand: "stackfork seed", LastRun: &LastRun{Outcome: "failed"}}, up,
			"running (seed failed)", "ok", true, stay},

		{"asleep", Instance{State: StateStopped, Sleeping: true, WakeURL: wake}, up,
			"sleeping", "off", false, "wake=Wake | " + asleep},
		{"asleep without an address", Instance{State: StateStopped, Sleeping: true}, up,
			"sleeping (URL wake unavailable)", "off", false, asleep},
		{"asleep, the last wake failed", Instance{State: StateStopped, Sleeping: true, WakeURL: wake},
			with(up, func(f *Facts) { f.IdleProblem = WakeFailed }),
			"sleeping (wake failed)", "off", false, "up=Start manually | wake=Wake | down=Stop and disable wake"},
		{"asleep, nobody asked Docker", Instance{State: StateStopped, Sleeping: true, WakeURL: wake}, Facts{Docker: DockerStatus{Deferred: true}, Now: now},
			"sleeping", "off", false, "wake=Wake | " + asleep},

		{"stopped", Instance{State: StateStopped, Services: []Service{down(db)}, Apps: apps}, up,
			"stopped", "off", false, "up=Start"},
		{"start failed on a stopped branch", Instance{State: StateStopped, LastRun: &LastRun{Command: "start-env", Outcome: "failed"}}, up,
			"stopped (start failed)", "off", false, "up=Start"},
		{"live run interrupted", Instance{State: StateStopped, LastRun: &LastRun{Trigger: "live", Outcome: "interrupted"}}, up,
			"stopped (live run interrupted)", "off", false, "up=Start"},
	} {
		v := Decide(c.inst, c.facts)
		blocked := c.facts.Docker.Silent() || c.facts.Doing != ""
		if v.Line() != c.line || v.Tone != c.tone || v.Live != c.live || acts(v) != c.acts || (v.Blocked != "") != blocked || v.Glyph == "" {
			t.Errorf("%s:\n got %q %s live=%t %q blocked=%q\nwant %q %s live=%t %q", c.name,
				v.Line(), v.Tone, v.Live, acts(v), v.Blocked, c.line, c.tone, c.live, c.acts)
		}
	}

	// Nothing else can begin while it goes: a retry of its seed, for example.
	if v := Decide(Instance{State: StateRunning, SeedCommand: "stackfork seed"}, with(up, func(f *Facts) { f.Doing = "Removing…" })); v.Blocked != "Removing… Wait for its end." || !v.Locked || v.Problem != "Seed failed" {
		t.Errorf("%+v", v)
	}

	// A silent Docker blocks what needs it on a branch that is stopped for sure.
	for _, i := range []Instance{{State: StateStopped}, {State: StateStopped, Sleeping: true, WakeURL: wake}, {State: StateStopped, Sleeping: true}} {
		v := Decide(i, silent)
		if v.Blocked != "Docker does not answer" || v.Locked || v.Reason != "" || v.Action(ActUp) == nil {
			t.Errorf("silent Docker: %+v", v)
		}
	}
	unsafe := []AppLink{{Label: "App", URL: "javascript:alert(1)", Running: true}}
	if v := Decide(Instance{State: StateRunning, Apps: unsafe}, up); v.Action(ActOpen) != nil {
		t.Errorf("an open visits only a web address: %+v", v.Actions)
	}
	if v := Decide(Instance{State: StatePartial, Services: []Service{db, app("web", "running", HostInfo{Port: 3000, Listened: true})}}, up); v.Actions[0].Service != "host:web" {
		t.Errorf("the restart must name the app: %+v", v.Actions[0])
	}
	if v := Decide(Instance{State: StateStopped, Sleeping: true, WakeURL: "javascript:alert(1)"}, up); v.Action(ActWake) != nil {
		t.Errorf("a wake visits only a web address: %+v", v.Actions)
	}
}

// writeModel replaces the instance's snapshot and changes its manifest.
func writeModel(t *testing.T, dir string, services map[string]any, change func(*state.Manifest)) {
	t.Helper()
	if err := state.WritePrivate(filepath.Join(dir, "compose.json"), map[string]any{"services": services}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "manifest.json")
	m, err := state.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	change(m)
	if err := state.WritePrivate(path, m); err != nil {
		t.Fatal(err)
	}
}

// A container that the last start did not select is not missing: hybrid mode
// starts the others by name, and a profile starts only when it is asked for.
func TestServiceThatTheLastStartLeftOutIsNotMissing(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	root := gitRepo(t, "main")
	writeInstance(t, base, "sf-left-1", root, "main", nil, nil)
	services := map[string]any{"db": map[string]any{}, "web": map[string]any{}, "mail": map[string]any{"profiles": []any{"dev"}}}
	ps := func(web, mail string) { // "" has no container
		rows := []string{psLine(t, "sf-left-1", "db", "running", "Up 5 minutes", "")}
		for service, status := range map[string]string{"web": web, "mail": mail} {
			if status != "" {
				rows = append(rows, psLine(t, "sf-left-1", service, status, "", ""))
			}
		}
		t.Setenv("DOCKER_FAKE_PS", strings.Join(rows, "\n"))
	}
	for _, c := range []struct {
		name, web, mail string
		started         []string
		profiles        []string
		line            string
	}{
		{"hybrid replaced web", "exited", "exited", []string{"db"}, nil, "running"},
		{"the whole stack was started", "exited", "exited", nil, nil, "partial (web is down)"},
		{"the profile was not asked for", "running", "exited", nil, nil, "running"},
		{"the profile was asked for", "running", "exited", nil, []string{"dev"}, "partial (mail is down)"},
		{"every profile was asked for", "running", "exited", nil, []string{"*"}, "partial (mail is down)"},
		{"the container of a named service is gone", "", "exited", []string{"db", "web"}, nil, "partial (web is down)"},
		{"the container of a profile is gone", "running", "", nil, []string{"dev"}, "partial (mail is down)"},
		{"nobody asked for the profile that has no container", "running", "", nil, nil, "running"},
		{"an older record says nothing of a missing container", "", "", nil, nil, "running"},
	} {
		ps(c.web, c.mail)
		writeModel(t, filepath.Join(base, "sf-left-1"), services, func(m *state.Manifest) { m.UpServices, m.UpProfiles = c.started, c.profiles })
		inst := collectOne(t, base)
		if got := inst.View.Line(); got != c.line || inst.ComposeRunning() != (c.line == "running") {
			t.Errorf("%s: %q, compose running %t, want %q", c.name, got, inst.ComposeRunning(), c.line)
		}
		if warned := len(inst.Warnings) > 0; warned != (c.line != "running" && c.web != "" && c.mail != "") { // it names containers that ended
			t.Errorf("%s: the warnings and the state disagree: %q", c.name, inst.Warnings)
		}
	}
}

// A service that is scaled to zero or run by a provider never has a container.
// A cleanup can remove the one of a finished job, and a service that waited for
// the job and started shows that it finished.
func TestServiceThatNeedsNoContainerIsNotMissing(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	writeInstance(t, base, "sf-zero-1", gitRepo(t, "main"), "main", nil, nil)
	waits := func(condition string) map[string]any {
		return map[string]any{"depends_on": map[string]any{"batch": map[string]any{"condition": condition}}}
	}
	const completed = "service_completed_successfully"
	for _, c := range []struct {
		batch, web map[string]any
		state      string // of the container of web, which the last start left out
		want       string
	}{
		{map[string]any{"scale": 0}, nil, "", "running"},
		{map[string]any{"deploy": map[string]any{"replicas": 0}}, nil, "", "running"},
		{map[string]any{"provider": map[string]any{"type": "model"}}, nil, "", "running"},
		{nil, waits(completed), "running", "running"},
		{nil, waits(completed), "exited", "running"},
		{nil, waits(completed), "created", "partial (batch is down)"},
		{nil, waits(completed), "", "partial (batch is down)"},
		{nil, waits("service_started"), "running", "partial (batch is down)"},
	} {
		rows := psLine(t, "sf-zero-1", "db", "running", "Up 5 minutes", "")
		if c.state != "" {
			rows += "\n" + psLine(t, "sf-zero-1", "web", c.state, "", "")
		}
		t.Setenv("DOCKER_FAKE_PS", rows)
		writeModel(t, filepath.Join(base, "sf-zero-1"), map[string]any{"db": nil, "batch": c.batch, "web": c.web}, func(m *state.Manifest) { m.UpServices = []string{"batch", "db"} })
		if got := collectOne(t, base).View.Line(); got != c.want {
			t.Errorf("batch %v, web %v %q: %q, want %q", c.batch, c.web, c.state, got, c.want)
		}
	}
}

// A restart of the whole branch leaves alone what a restart must not touch.
func TestRestartTargets(t *testing.T) {
	app := func(name, st string, h HostInfo, planned bool) Service {
		return Service{Name: HostPrefix + name, Label: name, Kind: "host", State: st, Host: &h, Planned: planned}
	}
	services, apps := Instance{Services: []Service{
		{Name: "by-hand", State: "running", LeftOut: true}, {Name: "db", State: "running"}, {Name: "gone", State: StateStopped}, {Name: "mail", State: ServiceOptional},
		{Name: "migrate", State: "exited", Finished: true}, {Name: "queue", State: "exited"}, {Name: "replaced", State: "exited", LeftOut: true},
		app("job", "running", HostInfo{}, false), app("off", "exited", HostInfo{Listened: true}, true), app("web", "running", HostInfo{Listened: true}, false), app("worker", "running", HostInfo{}, true),
	}}.RestartTargets()
	if got := strings.Join(services, " ") + " | " + strings.Join(apps, " "); got != "by-hand db queue | web worker" {
		t.Errorf("got %s", got)
	}
}

// Auto sleep stops the services on purpose: no warning asks to restart them.
func TestAutoSleepIsNoWarning(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	writeInstance(t, base, "sf-idle-1", gitRepo(t, "main"), "main", []string{"db", "web"}, nil)
	ps := func(db string) {
		t.Setenv("DOCKER_FAKE_PS", psLine(t, "sf-idle-1", "db", db, "", "")+"\n"+psLine(t, "sf-idle-1", "web", "exited", "", ""))
	}
	for _, c := range []struct {
		name, db string
		idle     state.Idle
		line     string
		warnings int
	}{
		{"on its way", "running", state.Idle{Minutes: 30, Containers: []string{"id"}, Pending: true, PendingTarget: "exited"}, "changing state (going to sleep)", 0},
		{"asleep", "exited", state.Idle{Minutes: 30, Containers: []string{"id"}}, "sleeping (URL wake unavailable)", 0},
		{"a stop that is no sleep", "exited", state.Idle{Minutes: 30}, "stopped", 1},
		{"a service that ended after a wake", "running", state.Idle{Minutes: 30, Containers: []string{"id"}}, "partial (web is down)", 1},
	} {
		ps(c.db)
		if err := c.idle.Save(filepath.Join(base, "sf-idle-1")); err != nil {
			t.Fatal(err)
		}
		if inst := collectOne(t, base); inst.View.Line() != c.line || len(inst.Warnings) != c.warnings {
			t.Errorf("%s: %s %q, want %s and %d warnings", c.name, inst.View.Line(), inst.Warnings, c.line, c.warnings)
		}
	}
}

// An app of the plan counts from its first start. One that the plan gives no
// port may be a worker: it runs, and it never answers.
func TestPlannedAppThatNeverAnswered(t *testing.T) {
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	code := 1
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir()) // no configured mode: container
	for _, c := range []struct {
		name  string
		step  knowledge.Step
		alive bool
		line  string
	}{
		{"server", knowledge.Step{ID: "web", Kind: knowledge.KindHost, Name: "web", Cmd: "npm run dev", PortEnv: []string{"PORT"}}, true, "partial (web does not answer)"},
		{"worker", knowledge.Step{ID: "web", Kind: knowledge.KindHost, Name: "web", Cmd: "npm run worker"}, true, "running"},
		{"worker that ended", knowledge.Step{ID: "web", Kind: knowledge.KindHost, Name: "web", Cmd: "npm run worker"}, false, "partial (web ended, exit 1)"},
		{"another app", knowledge.Step{ID: "api", Kind: knowledge.KindHost, Name: "api", Cmd: "npm run api", Port: 4000}, false, "running"},
		{"a step of the mode that Start does not use", knowledge.Step{ID: "web", Kind: knowledge.KindHost, Name: "web", Cmd: "npm run worker", Modes: []string{knowledge.ModeHybrid}}, false, "running"},
	} {
		proc := state.HostProc{PID: os.Getpid(), StartedAt: start, Cmdline: os.Args, Port: 40999}
		rec := state.HostRecord{Name: "web", PID: os.Getpid(), SupervisorPID: os.Getpid(), StartedAt: time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), Port: 40999}
		if !c.alive {
			proc.PID, proc.StartedAt = 999999, "1970-01-01T00:00:00Z"
			rec.PID, rec.SupervisorPID, rec.ExitedAt, rec.ExitCode = 999999, 999999, "2026-10-23T17:12:00Z", &code
		}
		base, dir := hostInstance(t, map[string]state.HostProc{"web": proc})
		if err := state.WriteHostRecord(dir, rec); err != nil {
			t.Fatal(err)
		}
		m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(m.Root, ".stackfork"), 0o700); err != nil {
			t.Fatal(err)
		}
		k := knowledge.Knowledge{Plan: knowledge.Plan{Status: knowledge.PlanRecorded, Steps: []knowledge.Step{c.step}}}
		if err := k.Save(filepath.Join(m.Root, ".stackfork", "knowledge.json")); err != nil {
			t.Fatal(err)
		}
		if got := collectOne(t, base).View.Line(); got != c.line {
			t.Errorf("%s: %q, want %q", c.name, got, c.line)
		}
		if len(c.step.Modes) > 0 { // the same app when Start uses that mode
			cfg := config.Config{Mode: c.step.Modes[0]}
			if err := cfg.Save(); err != nil {
				t.Fatal(err)
			}
			if got := collectOne(t, base).View.Line(); got != "partial (web ended, exit 1)" {
				t.Errorf("%s, in %s mode: %q", c.name, cfg.Mode, got)
			}
		}
	}
}

// A stop by a person holds for the process that was stopped, also when it left
// no record of its own, and not for the one that replaces it.
func TestStopByAPersonBelongsToItsProcess(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	base, dir := hostInstance(t, map[string]state.HostProc{"web": {PID: 999999, StartedAt: "1970-01-01T00:00:00Z", Cmdline: []string{"x"}, Port: 40999}})
	path := filepath.Join(dir, "manifest.json")
	m, err := state.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(m.Root, ".stackfork"), 0o700); err != nil {
		t.Fatal(err)
	}
	k := knowledge.Knowledge{Plan: knowledge.Plan{Status: knowledge.PlanRecorded, Steps: []knowledge.Step{{ID: "web", Kind: knowledge.KindHost, Name: "web", Cmd: "npm run dev"}}}}
	if err := k.Save(filepath.Join(m.Root, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	want := func(when, line string) {
		t.Helper()
		if got := collectOne(t, base).View.Line(); got != line {
			t.Errorf("%s: %q, want %q", when, got, line)
		}
	}
	want("no record", "partial (web ended)")
	stop := func() {
		if err := lifecycle.StopHost(io.Discard, dir, "web", time.Second, true); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	want("stopped by a person", "running")
	m.HostProcs["web"] = state.HostProc{PID: 999998, StartedAt: "1970-01-01T00:00:00Z", Cmdline: []string{"x"}, Port: 40999}
	if err := state.WritePrivate(path, m); err != nil {
		t.Fatal(err)
	}
	want("the process that replaced it", "partial (web ended)")
	stop()
	want("that one stopped too", "running")
}

// While Docker is silent an app outside it opens only if it answers. When the
// main one does not, another one that does is not called the app.
func TestSilentMainAppIsNotReplaced(t *testing.T) {
	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\nexit 1\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	const silent = 1 // nothing listens on port 1
	answers := startListener(t)
	for name, k := range map[string]*knowledge.Knowledge{
		"guessed": nil,
		"recorded, with a link to each": {Entry: &knowledge.Entry{Service: "web", Port: 3000},
			Links: []knowledge.Link{{Name: "Admin", Path: "/admin"}, {Name: "API", Service: "api", Port: 4000}}},
	} {
		base, root := t.TempDir(), gitRepo(t, "main")
		writeInstance(t, base, "sf-main-1", root, "main", nil, nil)
		if k != nil {
			if err := k.Save(filepath.Join(root, ".stackfork", "knowledge.json")); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range []struct {
			web, api int
			open     int // the port that Open App visits, 0 without one
			running  []string
		}{
			{answers, silent, answers, []string{"App", "Admin"}},
			{silent, answers, 0, []string{"api", "API"}},
			{silent, silent, 0, nil},
		} {
			writeModel(t, filepath.Join(base, "sf-main-1"), map[string]any{"db": map[string]any{}}, func(m *state.Manifest) {
				m.WantRunning, m.Routes = true, map[string]int{"web": c.web, "api": c.api}
			})
			inst := collectOne(t, base)
			open := ""
			if a := inst.View.Action(ActOpen); a != nil {
				open = a.URL
			}
			if want := fmt.Sprintf(":%d", c.open); (open != "") != (c.open != 0) || open != "" && !strings.Contains(open, want) {
				t.Errorf("%s, web on %d, api on %d: Open App visits %q", name, c.web, c.api, open)
			}
			for _, a := range inst.Apps {
				if a.Running != slices.Contains(c.running, a.Label) {
					t.Errorf("%s, web on %d, api on %d: %+v", name, c.web, c.api, a)
				}
			}
		}
	}
}

// Without an answer from Docker only a recorded stop or a confirmed sleep
// reads as stopped, and a busy port is not blamed on another process.
func TestSilentDockerIsUnknownWithoutProofOfAStop(t *testing.T) {
	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\necho 'Cannot connect to the Docker daemon' >&2\nexit 1\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	base := t.TempDir()
	port := startListener(t)
	for project, change := range map[string]func(*state.Manifest){
		"sf-a-started":  func(m *state.Manifest) { m.WantRunning = true },
		"sf-b-prepared": func(*state.Manifest) {},
		"sf-c-stopped":  func(m *state.Manifest) { m.Stopped = true },
		"sf-d-asleep":   func(m *state.Manifest) { m.WantRunning = true },
	} {
		writeInstance(t, base, project, gitRepo(t, "main"), "main", nil, []state.PortAlloc{{Service: "db", Target: 5432, Host: port}})
		writeModel(t, filepath.Join(base, project), map[string]any{"db": map[string]any{}, "mail": map[string]any{"profiles": []any{"dev"}}}, change)
	}
	if err := (state.Idle{Minutes: 30, Containers: []string{"id"}}).Save(filepath.Join(base, "sf-d-asleep")); err != nil {
		t.Fatal(err)
	}
	inv, err := Collect(Options{NewStateBase: base, LegacyStateBase: t.TempDir(), Version: "test"})
	if err != nil || !inv.Docker.Silent() || len(inv.Instances) != 4 {
		t.Fatal(inv, err)
	}
	for _, i := range inv.Instances {
		want := map[string]string{
			"sf-a-started":  "unknown unknown (Docker does not answer) live=true db=unknown mail=optional",
			"sf-b-prepared": "unknown unknown (Docker does not answer) live=false db=unknown mail=optional",
			"sf-c-stopped":  "stopped stopped live=false db=stopped mail=optional",
			"sf-d-asleep":   "stopped sleeping live=false db=stopped mail=optional",
		}[i.Project]
		got := i.State + " " + i.View.Line() + " live="
		if i.View.Live {
			got += "true"
		} else {
			got += "false"
		}
		for _, s := range i.Services {
			got += " " + s.Name + "=" + s.State
		}
		if got != want || len(i.Warnings) != 0 {
			t.Errorf("%s:\n got %s %q\nwant %s", i.Project, got, i.Warnings, want)
		}
	}
}
