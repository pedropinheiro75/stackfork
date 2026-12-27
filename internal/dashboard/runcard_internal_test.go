package dashboard

import (
	"bytes"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/runs"
)

func runInst(lr *inventory.LastRun, mutate func(*inventory.Instance)) inventory.Instance {
	i := inst("acme-web", "sf-acme-web-2ffa6841c75d", "feature-login", "stopped", false, time.Now())
	i.Root, i.Lane = "/src/acme-web/.worktrees/feature-login", 1
	i.LastRun = lr
	if mutate != nil {
		mutate(&i)
	}
	return decided(i)
}

// viewInst is runInst for a rule that needs more than the instance.
func viewInst(f inventory.Facts, mutate func(*inventory.Instance)) inventory.Instance {
	i := runInst(nil, mutate)
	f.Now = time.Now()
	i.View = inventory.Decide(i, f)
	return i
}

// ago5 is 5 hours: the cases get it when the test program starts, and a minute can be over
// before a test reads them.
func ago5() time.Time { return time.Now().Add(-5 * time.Hour) }

// rowCases are the states of a branch and what its row says and offers in each.
// The text has no icons (rowHTML).
var rowCases = []struct {
	name string
	inst inventory.Instance
	want []string // fragments of the row
	not  []string
}{
	{"sleeping", runInst(nil, func(i *inventory.Instance) {
		i.Sleeping = true
		i.IdleMinutes = 30
		i.WakeURL = "http://branch.localhost"
		i.Memory = "0 MiB"
	}), []string{"node-sleep", ">Sleeping</span>", `<span class="twig-address" title="branch.localhost">branch.localhost</span>`, `<span class="sr-only">Memory </span>0 MB`,
		`href="http://branch.localhost" target="_blank" rel="noopener" data-key="P/wake">Wake</a>`,
		`data-action="up" data-project="P"><span class="menu-label">Start manually</span>`, ">Stop and disable wake<"}, []string{`data-key="P/up"`, `data-key="P/down"`}},
	{"sleeping without an address", runInst(nil, func(i *inventory.Instance) { i.Sleeping, i.IdleMinutes = true, 30 }),
		[]string{`<span class="state-reason">URL wake unavailable</span>`, `data-key="P/up">Start manually</button>`, ">Stop and disable wake<"}, []string{"/menu/up", "/wake"}},
	{"the last wake failed", viewInst(inventory.Facts{Docker: inventory.DockerStatus{Reachable: true}, IdleProblem: inventory.WakeFailed}, func(i *inventory.Instance) {
		i.Sleeping, i.IdleMinutes, i.WakeURL = true, 30, "http://branch.localhost/?a=1&b=2"
	}), []string{`data-problem="1"`, `<span class="state-problem">Wake failed</span>`, `data-key="P/up">Start manually</button>`,
		`<a role="menuitem" class="menu-item" tabindex="-1" data-key="P/menu/wake" href="http://branch.localhost/?a=1&amp;b=2"`}, []string{`data-key="P/wake"`}},
	{"going to sleep", runInst(nil, func(i *inventory.Instance) {
		i.State, i.IdlePending, i.PendingTarget, i.PendingUntil, i.WakeURL = "partial", true, "exited", time.Now().Add(time.Hour), "http://branch.localhost"
	}), []string{"state-busy", "Changing state", `<span class="state-reason">going to sleep</span>`, ">Wake</a>", `data-key="P/down"`}, []string{`data-action="up"`, "idle-on"}},
	{"waking up, nothing runs and no address", runInst(nil, func(i *inventory.Instance) {
		i.IdlePending, i.PendingTarget, i.PendingUntil = true, "running", time.Now().Add(time.Hour)
	}), []string{"waking up", ">Stop and disable wake<"}, []string{`data-action="up"`, "narrow-only", `data-key="P/down"`}},
	{"sleep not confirmed", runInst(nil, func(i *inventory.Instance) {
		i.State, i.IdlePending, i.PendingTarget = "partial", true, "exited"
		i.Services = []inventory.Service{{Name: "db", State: "running"}, {Name: "web", State: "exited"}}
	}), []string{"Not confirmed", `<span class="state-reason">db still runs</span>`, ">Start manually</button>"}, []string{"Partial"}},
	{"a service is down", runInst(nil, func(i *inventory.Instance) {
		i.State = "partial"
		i.Services = []inventory.Service{{Name: "db", State: "exited"}, {Name: "web", State: "running"}}
	}), []string{"node-on", "Partial", `<span class="state-reason">db is down</span>`, `title="Start the stopped services">Start</button>`,
		`data-key="P/menu/restart" data-action="restart" data-project="P"><span class="menu-label">Restart</span>`}, []string{`data-key="P/restart"`}},
	{"a local app does not answer", runInst(nil, func(i *inventory.Instance) {
		i.State = "partial"
		i.Services = []inventory.Service{{Name: "host:web", Label: "web", Kind: "host", State: "running", Host: &inventory.HostInfo{Port: 3000, Listened: true}}}
	}), []string{`data-action="restart" data-project="P" data-service="host:web" data-key="P/restart/service">Restart web</button>`, "web does not answer"}, []string{`data-action="up"`}},
	{"Docker is silent", viewInst(inventory.Facts{}, func(i *inventory.Instance) {
		i.State, i.WantRunning = "unknown", true
		i.Services = []inventory.Service{
			{Name: "db", State: "unknown", Endpoints: []inventory.Endpoint{{Scheme: "tcp", URL: "127.0.0.1:20001", Container: 5432, Known: true}}},
			{Name: "mail", State: "optional"},
			{Name: "host:web", Label: "web", Kind: "host", State: "exited", Meta: "exited 1 at 17:12", Host: &inventory.HostInfo{}},
		}
	}), []string{`<span class="state state-unknown">Unknown</span>`, `<span class="state-reason">Docker does not answer</span>`, `title="127.0.0.1:20001 (unknown)">:20001</span>`,
		`data-action="service-start" data-project="P" data-service="host:web"`},
		[]string{`data-action="up"`, `data-action="down"`, `data-key="P/service/db/st`, `data-key="P/service/mail/st`, `data-key="P/service/mail/menu/restart"`, `data-key="P/service/db/menu/restart"`, "(stopped)"}},
	{"Docker is silent and a run is in progress", viewInst(inventory.Facts{}, func(i *inventory.Instance) {
		i.State, i.LastRun = "unknown", &inventory.LastRun{ID: 9, Command: "start-env", Outcome: "running"}
	}), []string{`href="#environment/P/runs/9" data-key="P/run" aria-label="View run of acme-web feature-login"`}, []string{"disabled"}},
	{"Docker is silent and the branch sleeps", viewInst(inventory.Facts{}, func(i *inventory.Instance) {
		i.Sleeping, i.IdleMinutes, i.WakeURL = true, 30, "http://branch.localhost"
		i.Services = []inventory.Service{{Name: "db", State: "stopped"}}
	}), []string{"Sleeping", `data-key="P/wake" disabled title="Docker does not answer">Wake</button>`,
		`data-key="P/menu/up" data-action="up" data-project="P" disabled title="Docker does not answer"`},
		[]string{"href=", `data-action="service-start"`}},
	{"checkout gone and Docker is silent", viewInst(inventory.Facts{}, func(i *inventory.Instance) { i.State = "missing-checkout" }),
		[]string{`data-run="stackfork gc" disabled title="Docker does not answer">Clean up</button>`}, nil},
	{"checkout gone", runInst(nil, func(i *inventory.Instance) { i.State = "missing-checkout" }),
		[]string{"node-off", "Checkout missing", "its folder is gone", `data-run="stackfork gc" title="stackfork gc">Clean up</button>`}, []string{`data-action="up"`}},
	{"pinned", runInst(nil, func(i *inventory.Instance) {
		i.State = "running"
		i.Pinned = true
		i.IdleMinutes = 20
		i.Memory = "120 MiB"
	}), []string{`<span class="tag" title="Auto sleep leaves this branch awake">Pinned</span>`, ">Unpin<", ">after 20 min<", "120 MB"}, nil},
	{"reload tag per service", runInst(nil, func(i *inventory.Instance) {
		hl, hh := knowledge.ReloadText(knowledge.ReloadRebuild, false)
		i.Services = []inventory.Service{
			{Name: "web", State: "running", Reload: "rebuild", ReloadLabel: hl, ReloadHint: hh},
			{Name: "db", State: "running"},
		}
	}), []string{`<span class="tag" title="The code is baked into the image: after an edit, run Start or stackfork up --build.">rebuild on change</span>`}, []string{"hot reload"}},
	{"local apps show their summary line", runInst(nil, func(i *inventory.Instance) {
		code := 1
		i.State = "partial"
		i.Services = []inventory.Service{
			{Name: "host:app", Label: "app", Kind: "host", Image: "host", State: "running", Meta: "pid 4242 \u00b7 312 MB \u00b7 3% CPU \u00b7 up 12m",
				Host: &inventory.HostInfo{PID: 4242, Listening: true}},
			{Name: "host:api", Label: "api", Kind: "host", Image: "host", State: "exited", Meta: "exited 1 at 17:12",
				Host: &inventory.HostInfo{ExitCode: &code}},
		}
	}), []string{`title="2 local apps: app, api">2</span>`, `>pid 4242 · 312 MB · 3% CPU · up 12m</span>`, `>exited 1 at 17:12</span>`}, nil},
	{"a local app that is up but not listening yet", runInst(nil, func(i *inventory.Instance) {
		i.State = "running"
		i.Services = []inventory.Service{{Name: "host:app", Label: "app", Kind: "host", Image: "host", State: "starting", Meta: "pid 4242 \u00b7 up 3s",
			Host: &inventory.HostInfo{PID: 4242}}}
	}), []string{"state-busy", "Starting…", `data-action="service-stop"`}, []string{`data-action="service-start"`, ">Stopped<"}},
	{"overrides: tag, and a Variables item for the branch and for each service", runInst(nil, func(i *inventory.Instance) {
		i.State, i.EnvOverrides = "running", 2
		i.Services = []inventory.Service{
			{Name: "web", Kind: "web", Image: "nginx", State: "running"},
			{Name: "host:app", Label: "app", Kind: "host", Image: "host", State: "running", Host: &inventory.HostInfo{PID: 4242, Listening: true}},
		}
	}), []string{`<a class="tag tag-attention" href="#environment/P/variables" data-key="P/envchip"`, ">2 overrides</a>",
		`<i data-key="P/menu/variables" data-to="environment/P/variables"><span class="menu-label">Variables</span><span class="menu-hint">2 changed</span>`,
		`<i data-key="P/service/web/menu/env" data-to="environment/P/variables/web">`, `<i data-key="P/service/host:app/menu/env" data-to="environment/P/variables/app">`}, nil},
	{"a hostile service name is escaped", runInst(nil, func(i *inventory.Instance) {
		i.State = "running"
		i.Services = []inventory.Service{{Name: `<"'&`, Kind: "web", Image: "nginx", State: "running"}}
	}), []string{`data-service="&lt;&#34;&#39;&amp;"`, `data-to="environment/P/variables/%3c%22%27%26"`}, []string{`data-service="<`, `data-service="<"`, `variables/<`}},
	{"a service with the name of a part of the row", runInst(nil, func(i *inventory.Instance) {
		i.State = "running"
		i.Services = []inventory.Service{{Name: "menu", State: "running"}, {Name: "run", State: "exited"}, {Name: "toggle", State: "running"}}
	}), []string{`data-key="P/service/menu/logs"`, `data-key="P/menu/logs"`}, nil},
	{"one override", runInst(nil, func(i *inventory.Instance) { i.EnvOverrides = 1 }),
		[]string{">1 override</a>"}, []string{"1 overrides"}},
	{"no overrides, no tag and no count", runInst(nil, func(i *inventory.Instance) {
		i.State = "running"
		i.Services = []inventory.Service{{Name: "web", Kind: "web", Image: "nginx", State: "stopped"}}
	}), []string{`data-to="environment/P/variables"`, `data-to="environment/P/variables/web"`}, []string{"envchip", "changed</span>", "override"}},
	{"stopped", runInst(nil, nil), []string{"node-off", ">Stopped</span>", `data-action="up" data-project="P" data-key="P/up">Start</button>`,
		`data-ask="reset" data-project="P" data-repo-action="reset" data-repo="/src/acme-web" data-path="/src/acme-web/.worktrees/feature-login"`, "Reset environment&hellip;",
		`data-key="P/menu/remove" data-ask="remove" data-project="P"`,
		`data-copy="stackfork down --instance P --volumes"`},
		[]string{`class="notice`, "Last start", "Starting", "Reset from main", `data-action="down"`}},
	{"worktree with a main instance", runInst(nil, func(i *inventory.Instance) { i.FromMain = true }),
		[]string{`data-ask="reset-main" data-project="P" data-repo-action="reset" data-from-main="1" data-repo="/src/acme-web" data-path="/src/acme-web/.worktrees/feature-login"`, "Reset from main&hellip;", "Reset environment&hellip;"},
		[]string{`class="notice`, "P/warnings/resetmain"}},
	{"recipe gap", runInst(nil, func(i *inventory.Instance) {
		i.FromMain, i.RecipeGap = true, true
		i.Warnings = []string{"warning: this worktree prepares with 1 Compose file (a.yaml); the main checkout's last prepare used 2 (b.yaml, a.yaml). Missing: b.yaml. To reuse the main checkout's recipe: stackfork --root /src/acme-web/.worktrees/feature-login reset --from-main"}
	}), []string{">1 warning</button>", `data-notice="warnings"`, "Missing: b.yaml", `<div class="notice-actions"><button type="button" class="btn btn-small" data-ask="reset-main" data-project="P" data-repo-action="reset" data-from-main="1" data-repo="/src/acme-web" data-path="/src/acme-web/.worktrees/feature-login" data-key="P/warnings/resetmain"`, ">Reset from main&hellip;</button>"},
		[]string{"Run command", "Copy command"}},
	{"a warning names a command", runInst(nil, func(i *inventory.Instance) {
		i.Warnings = []string{"port 5432 is busy - `stackfork prepare --reassign-ports` picks another", "db exited - try `stackfork restart db`"}
	}), []string{">2 warnings</button>", "<code>stackfork restart db</code>", `data-run="stackfork restart db"><span class="menu-label">Run command</span><span class="menu-cmd mono">stackfork restart db</span>`}, []string{"warnings/resetmain", "Reset from main"}},
	{"failed reset from main", runInst(&inventory.LastRun{ID: 14, Command: "reset", Trigger: "dashboard", Outcome: "failed", FailedStep: "prepare", StartedAt: ago5(), EndedAt: ago5(),
		Retry: "stackfork --root /src/acme-web/.worktrees/feature-login reset --yes --from-main", Tail: "boom"}, nil),
		[]string{`Reset failed at step <code class="mono">prepare</code>`, `data-ask="reset-main" data-project="P" data-repo-action="reset" data-from-main="1" data-repo="/src/acme-web" data-path="/src/acme-web/.worktrees/feature-login" data-branch="feature-login" data-key="P/run/retry" title="Reset again"`},
		[]string{`data-run="stackfork --root`}},
	{"resetting", runInst(&inventory.LastRun{ID: 12, Command: "reset", Trigger: "dashboard", Outcome: "running", Step: "down", StepN: 3, StepTotal: 8, StartedAt: ago5()}, nil),
		[]string{`title="step 3 of 8: down"`, "Resetting…"}, []string{"Starting…", `class="notice`}},
	{"failed reset", runInst(&inventory.LastRun{ID: 13, Command: "reset", Trigger: "dashboard", Outcome: "failed", FailedStep: "up", StartedAt: ago5(), EndedAt: ago5(),
		Retry: "stackfork --root /src/acme-web/.worktrees/feature-login reset --yes", Tail: "no space left"}, nil),
		[]string{`Reset failed at step <code class="mono">up</code>`, `data-ask="reset" data-project="P" data-repo-action="reset" data-repo="/src/acme-web" data-path="/src/acme-web/.worktrees/feature-login" data-branch="feature-login" data-key="P/run/retry" title="Reset again"`, "no space left"},
		[]string{"Start failed", `data-repo-action="start"`, `data-run="stackfork --root`}},
	{"failed env change", runInst(&inventory.LastRun{ID: 14, Command: "env", Trigger: "dashboard", Outcome: "failed", FailedStep: "restart-api", StartedAt: ago5(), EndedAt: ago5(),
		Retry: "stackfork --instance P host restart api", Tail: "Error: boom"}, nil),
		[]string{`Env change failed at step <code class="mono">restart-api</code>`, `data-dismiss-run="14"`, ">Dismiss<"}, []string{"Start failed"}},
	{"starting", runInst(&inventory.LastRun{ID: 3, Command: "start-env", Trigger: "cli", Outcome: "running", Step: "seed", StepN: 3, StepTotal: 6, StartedAt: ago5()}, nil),
		[]string{"node-on", `title="step 3 of 6: seed"`, "Starting…", `<span class="state-reason">step 3 of 6</span>`, `href="#environment/P/runs/3" data-key="P/run" aria-label="View run of acme-web feature-login"`},
		[]string{">Stopped<", `class="notice`, `data-action="up"`, `data-action="down"`}},
	{"failed start-env", runInst(&inventory.LastRun{ID: 4, Command: "start-env", Trigger: "dashboard", Outcome: "failed", FailedStep: "app", StartedAt: ago5(), EndedAt: ago5(),
		Retry: "stackfork --root /src/acme-web/.worktrees/feature-login start-env", Tail: "line 1\nboom <b>"}, nil),
		[]string{`class="notice notice-failed" data-notice="run" data-run-outcome="failed"`, `Start failed at step <code class="mono">app</code>`, `data-repo-action="start" data-repo="/src/acme-web" data-path="/src/acme-web/.worktrees/feature-login" data-branch="feature-login" data-key="P/run/retry"`,
			`data-repo="/src/acme-web"`, `data-path="/src/acme-web/.worktrees/feature-login"`, "title=\"line 1\nboom &lt;b&gt;\">boom &lt;b&gt;</span>", `href="#environment/P/runs/4/app"`, ">View log<"}, []string{`data-notice="seed"`, "Last start"}},
	{"failed up", runInst(&inventory.LastRun{ID: 5, Command: "up", Trigger: "cli", Outcome: "failed", FailedStep: "up", StartedAt: ago5(), EndedAt: ago5(),
		Retry: "stackfork --instance P up"}, nil),
		[]string{`data-run="stackfork --instance P up"`, ">Retry<"}, []string{`data-repo-action="start"`, "notice-detail"}},
	{"failed without a step", runInst(&inventory.LastRun{ID: 6, Command: "up", Trigger: "cli", Outcome: "failed", StartedAt: ago5(), EndedAt: ago5()}, nil),
		[]string{`<span class="notice-title">Start failed</span>`}, []string{">Retry<", ">View log<", "<code"}},
	{"interrupted", runInst(&inventory.LastRun{ID: 7, Command: "start-env", Trigger: "cli", Outcome: "interrupted", FailedStep: "up", StartedAt: ago5(),
		Retry: "stackfork --root /src/acme-web/.worktrees/feature-login start-env"}, nil),
		[]string{`class="notice notice-attention" data-notice="run" data-run-outcome="interrupted"`, "Start interrupted at step", ">Retry<"}, []string{"notice-failed"}},
	{"succeeded", runInst(&inventory.LastRun{ID: 8, Command: "up", Trigger: "cli", Outcome: "succeeded", StartedAt: ago5(), EndedAt: ago5().Add(41 * time.Second)}, nil),
		[]string{`href="#environment/P/runs/8"><span class="menu-label">Last start</span><span class="menu-hint">41 s, 5 h ago</span>`}, []string{`class="notice`}},
	{"seed failure reported once", runInst(&inventory.LastRun{ID: 9, Command: "start-env", Trigger: "cli", Outcome: "failed", FailedStep: "seed", StartedAt: ago5(), EndedAt: ago5(),
		Retry: "stackfork --instance P seed", Tail: "duplicate key"}, func(i *inventory.Instance) {
		i.SeedCommand, i.SeedForce, i.SeedDone = "stackfork --instance P seed", "stackfork --instance P seed --force", "stackfork --instance P seed --mark-done"
		i.SeedError, i.SeedRun, i.SeedStep = "duplicate key", 9, "seed"
	}), []string{`data-notice="seed"`, "Database seed failed", ">duplicate key</span>", `href="#environment/P/runs/9/seed"`, ">View log<", `data-run="stackfork --instance P seed" data-key="P/seed/retry"`,
		`data-run="stackfork --instance P seed --mark-done"`, `data-run="stackfork --instance P seed --force"`}, []string{`data-notice="run"`, "Start failed"}},
	{"interrupted at the seed shows both", runInst(&inventory.LastRun{ID: 11, Command: "start-env", Trigger: "cli", Outcome: "interrupted", FailedStep: "seed", StartedAt: ago5(),
		Retry: "stackfork --root /src/acme-web/.worktrees/feature-login start-env"}, func(i *inventory.Instance) {
		i.SeedCommand, i.SeedDone, i.SeedForce = "stackfork --instance P seed", "d", "f"
		i.SeedRun, i.SeedStep = 11, "seed"
	}), []string{`data-notice="seed"`, `data-run-outcome="interrupted"`, "Start interrupted at step"}, nil},
	{"live run in progress", runInst(&inventory.LastRun{ID: 30, Command: "live", Trigger: "live", Outcome: "running", Step: "rebuild", StepN: 2, StepTotal: 4, StartedAt: ago5()}, nil),
		[]string{`title="step 2 of 4: rebuild"`, "Starting…"}, []string{`class="notice`, "Resetting"}},
	{"live run failed", runInst(&inventory.LastRun{ID: 31, Command: "live", Trigger: "live", Outcome: "failed", FailedStep: "migrate", StartedAt: ago5(), EndedAt: ago5(),
		Retry: "stackfork --instance P up", Tail: "boom"}, nil),
		[]string{`class="notice notice-failed" data-notice="run"`, `Live run failed at step <code class="mono">migrate</code>`, `data-live-op="resume" data-repo="/src/acme-web" data-key="P/run/retry" title="Resume live mode">Resume<`},
		[]string{">Retry<", `data-run="stackfork --instance P up`, `data-repo-action="start"`}},
	{"failed resume", runInst(&inventory.LastRun{ID: 33, Command: "up", Trigger: "resume", Outcome: "failed", StartedAt: ago5(), EndedAt: ago5()}, nil),
		[]string{">Resume failed</span>"}, []string{"Start failed"}},
	{"failed stop of what a branch left behind", runInst(&inventory.LastRun{ID: 34, Command: "cascade", Trigger: "cascade", Outcome: "failed", FailedStep: "down", StartedAt: ago5(), EndedAt: ago5()}, nil),
		[]string{"Cascade stop failed at step"}, []string{"Start failed", ">Retry<"}},
	{"live run succeeded", runInst(&inventory.LastRun{ID: 32, Command: "live", Trigger: "live", Outcome: "succeeded", StartedAt: ago5(), EndedAt: ago5().Add(41 * time.Second)}, nil),
		[]string{`<span class="menu-label">Last live run</span><span class="menu-hint">41 s, 5 h ago</span>`}, []string{`class="notice`}},
	{"cleanup suggest", runInst(nil, func(i *inventory.Instance) {
		i.Cleanup = &inventory.CleanupNote{Repo: "/src/acme-web", Path: i.Root, Branch: "feature-login", Title: "PR merged — clean up?", PR: 42, URL: "https://example.com/acme/web/pull/42", Ask: "suggest"}
	}), []string{`data-cleanup="suggest"`, "PR merged — clean up?", `<a href="https://example.com/acme/web/pull/42" target="_blank" rel="noopener" data-key="/src/acme-web/.worktrees/feature-login/cleanup/pr">#42</a>`,
		`data-live-op="clean" data-repo="/src/acme-web" data-path="/src/acme-web/.worktrees/feature-login"`, ">Clean up<", `data-live-op="keep"`, ">Keep<"}, []string{"Clean up now"}},
	{"cleanup auto", runInst(nil, func(i *inventory.Instance) {
		i.Cleanup = &inventory.CleanupNote{Repo: "/src/acme-web", Path: i.Root, Branch: "feature-login", Title: "Cleanup in 23 h", Ask: "auto"}
	}), []string{`data-cleanup="auto"`, "Cleanup in 23 h", ">Clean up now<", ">Keep<"}, []string{"<a "}},
	{"cleanup warning", runInst(nil, func(i *inventory.Instance) {
		i.Cleanup = &inventory.CleanupNote{Repo: "/src/acme-web", Path: i.Root, Branch: "feature<login", Title: "PR merged, but this worktree has uncommitted changes"}
	}), []string{`data-cleanup="warning"`, "uncommitted changes", "feature&lt;login"}, []string{"data-live-op", "notice-actions"}},
	{"seed notice of an older run", runInst(&inventory.LastRun{ID: 10, Command: "up", Trigger: "cli", Outcome: "failed", FailedStep: "up", StartedAt: ago5(), EndedAt: ago5(),
		Retry: "stackfork --instance P up"}, func(i *inventory.Instance) {
		i.SeedCommand, i.SeedDone, i.SeedForce = "stackfork --instance P seed", "d", "f"
		i.SeedRun, i.SeedStep = 8, "seed"
	}), []string{`data-notice="seed"`, `data-run-outcome="failed"`, "Start failed at step"}, nil},
	{"one-off tasks", runInst(nil, func(i *inventory.Instance) {
		i.OneOffRunning, i.OneOffLeftover, i.OneOffCleanup = 1, 2, "docker container prune --filter label=x"
	}), []string{">1 one-off task running</span>", ">2 leftover one-off containers</span>", `data-run="docker container prune --filter label=x"`, ">Clean up</button>"}, nil},
}

var icons = regexp.MustCompile(`<svg class="(?:i|g [^"]*)".*?</svg>`)

// rowHTML is the row of a branch, without the icons and with P for its project.
func rowHTML(t *testing.T, i inventory.Instance) string {
	t.Helper()
	var buf bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&buf, "branch-row", buildTrees([]inventory.Instance{i}, nil)[0].Rows[0]); err != nil {
		t.Fatal(err)
	}
	got := strings.ReplaceAll(icons.ReplaceAllString(buf.String(), ""), i.Project, "P")
	// Every row links to the page of its branch, to its logs and to its variables.
	// Without those "href=" is an address that the branch opens.
	if len(pageLink.FindAllString(got, -1)) != 1 || !logsLink.MatchString(got) || !varsLink.MatchString(got) {
		t.Fatalf("the row has no link to its page, to its logs or to its variables:\n%s", got)
	}
	got = logsLink.ReplaceAllString(pageLink.ReplaceAllString(got, "$1"), `<i data-key="$1$2">`)
	return varsLink.ReplaceAllString(got, `<i data-key="$1" data-to="$2">`)
}

var (
	pageLink = regexp.MustCompile(`<a href="#environment/[^"/]+" data-key="P/page">([^<]*)</a>`)
	varsLink = regexp.MustCompile(`<a [^>]*data-key="([^"]*/(?:variables|env))" href="#(environment/[^"/]+/variables[^"]*)"[^>]*>`)
	logsLink = regexp.MustCompile(`<a [^>]*data-key="([^"]*/logs)"[^>]*href="#environment/[^"/]+/logs[^"]*"[^>]*>|<a [^>]*href="#environment/[^"/]+/logs[^"]*" data-key="([^"]*/logs)"[^>]*>`)
)

var takesAway = regexp.MustCompile(`<button [^>]*data-(?:repo-action="reset"|action="service-stop")[^>]*>`)

// asksFirst says that each button that takes something away has its question (ask.js).
func asksFirst(t *testing.T, what, got string) {
	t.Helper()
	for _, b := range takesAway.FindAllString(got, -1) {
		ask := `data-ask="stop"`
		if strings.Contains(b, "data-repo-action") {
			ask = `data-ask="reset"`
		}
		if strings.Contains(b, "data-from-main") {
			ask = `data-ask="reset-main"`
		}
		if !strings.Contains(b, ask+" ") || !strings.Contains(b, `data-project="P"`) {
			t.Errorf("%s: no question before %s", what, b)
		}
	}
}

// While a branch is removed or reset, no button changes it, in the list and on its page.
// Without Docker a local app can still stop, and a person can still choose auto sleep.
func TestNothingElseWhileABranchGoes(t *testing.T) {
	button := regexp.MustCompile(`<button [^>]*data-(?:action|run|ask|repo-action|live-op)="[^>]*>`)
	key := regexp.MustCompile(`data-key="([^"]*)"`)
	works := func(f inventory.Facts, idle int, pinned bool) []string {
		in := viewInst(f, func(i *inventory.Instance) {
			i.State, i.IdleMinutes, i.Pinned, i.FromMain, i.RecipeGap = "running", idle, pinned, true, true
			i.SeedCommand, i.SeedError, i.SeedRun = "stackfork seed", "boom", 1
			i.OneOffLeftover, i.OneOffCleanup = 1, "docker rm c1"
			i.Warnings = []string{"db exited - try `stackfork restart db`"}
			i.Cleanup = &inventory.CleanupNote{Title: "Merged", Branch: "x", Path: "/src/x", Ask: "ask"}
			i.Services = []inventory.Service{{Name: "db", Kind: "db", State: "running"}, {Name: "web", Kind: "web", State: "exited"},
				{Name: "host:app", Label: "app", Kind: "host", State: "running", Host: &inventory.HostInfo{PID: 4242, Listening: true}},
				{Name: "host:gen", Label: "gen", Kind: "host", State: "exited", Host: &inventory.HostInfo{ID: "x"}}}
		})
		run := madeRun(1, "cli", "seed", runs.Failed, "seed failed 1")
		var on []string
		for _, html := range []string{rowHTML(t, in), branchHTML(t, "overview", in, run), branchHTML(t, "run 0", in, run)} {
			for _, b := range button.FindAllString(html, -1) {
				if !strings.Contains(b, " disabled ") {
					on = append(on, strings.TrimPrefix(key.FindStringSubmatch(b)[1], "P/"))
				} else if !strings.Contains(b, `title="`+in.View.Blocked+`"`) || strings.Count(b, " title=") != 1 {
					t.Errorf("it does not say why: %s", b)
				}
			}
		}
		return on
	}
	docker := inventory.DockerStatus{Reachable: true}
	for _, c := range []struct {
		sleep  string
		idle   int
		pinned bool
	}{{"idle-on", 0, false}, {"idle-pin", 30, false}, {"idle-unpin", 30, true}} {
		if got := works(inventory.Facts{Docker: docker, Doing: "Removing…"}, c.idle, c.pinned); len(got) > 0 {
			t.Errorf("%q", got)
		}
		away, all := works(inventory.Facts{}, c.idle, c.pinned), works(inventory.Facts{Docker: docker}, c.idle, c.pinned)
		for _, k := range []string{"menu/reset", "menu/resetmain", "menu/remove", "menu/seeddone", "menu/seedforce", "menu/" + c.sleep, "facts/idle", "run/seeddone", "warnings/resetmain", "/src/x/cleanup/clean", "service/host:app/stop", "service/host:gen/menu/remove"} {
			if !slices.Contains(away, k) || !slices.Contains(all, k) {
				t.Errorf("%s: without Docker %q, with it %q", k, away, all)
			}
		}
		for _, k := range []string{"service/db/stop", "oneoff/clean", "run/seed"} {
			if slices.Contains(away, k) || !slices.Contains(all, k) {
				t.Errorf("%s needs Docker: without it %q, with it %q", k, away, all)
			}
		}
	}
}

// Every state has its words and its actions. A key names one control of a row:
// the page finds the focus and the open menu again by it.
func TestBranchRow(t *testing.T) {
	key := regexp.MustCompile(` (?:data-key|id)="([^"]*)"`)
	for _, c := range rowCases {
		got := rowHTML(t, c.inst)
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: the row lacks %q\n%s", c.name, w, got)
			}
		}
		for _, n := range c.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: the row has %q\n%s", c.name, n, got)
			}
		}
		seen := map[string]bool{}
		for _, k := range key.FindAllStringSubmatch(got, -1) {
			if seen[k[1]] {
				t.Errorf("%s: two controls have the key %s", c.name, k[1])
			}
			seen[k[1]] = true
		}
		asksFirst(t, c.name, got)
	}
}

func TestServiceChipHostNotAnswering(t *testing.T) {
	c := serviceChip(inventory.Service{State: "running", Host: &inventory.HostInfo{Port: 3000}})
	if c.Class != "attention" || c.Label != "Running · not answering on :3000" {
		t.Errorf("%+v", c)
	}
	if c := serviceChip(inventory.Service{State: "running", Host: &inventory.HostInfo{Port: 3000, Listening: true}}); c.Label != "Running" {
		t.Errorf("%+v", c)
	}
	if c := serviceChip(inventory.Service{State: "finished", Meta: "exit 0 at 18:10"}); c.Class != "off" || c.Label != "Finished · exit 0 at 18:10" {
		t.Errorf("%+v", c)
	}
}
