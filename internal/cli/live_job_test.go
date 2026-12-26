package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/live"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	state_ "github.com/pedropinheiro75/stackfork/internal/state"
)

func lc(path, cat, svc string) live.Change {
	return live.Change{Path: path, Category: cat, Service: svc}
}

// liveFixture starts the instance once (run 1, a plain Start) and returns what
// a live run needs.
func liveFixture(t *testing.T, steps []knowledge.Step) (repo, state, log string, opts StartOptions) {
	t.Helper()
	root, state := reposEnv(t)
	repo = planRepo(t, root, steps)
	log = installFakeDocker(t)
	t.Setenv("DOCKER_FAKE_VOLUME_EXIT", "0") // the data exists: only a live up that created it seeds
	base := []string{"--state-dir", state, "--legacy-state-dir", t.TempDir()}
	if out, e, code := runCLI(t, append(base, "start-env", repo)...); code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
	return repo, state, log, StartOptions{Checkout: repo, NewStateBase: state, LegacyStateBase: t.TempDir(), Mode: knowledge.ModeContainer}
}

// dockerAfter is what the fake docker logged after offset.
func dockerAfter(t *testing.T, log string, offset int) string {
	t.Helper()
	b, _ := os.ReadFile(log)
	return string(b[offset:])
}

func fileSize(log string) int {
	b, _ := os.ReadFile(log)
	return len(b)
}

// forbidden are the Compose arguments a live run never passes (design D6).
var forbidden = []string{"down", "restart", "--volumes", "-V", "--renew-anon-volumes", "--remove-orphans", "--force-recreate", "prune"}

func assertNoForbiddenArgs(t *testing.T, dockerLog string) {
	t.Helper()
	for _, line := range strings.Split(dockerLog, "\n") {
		for _, tok := range strings.Fields(line) {
			for _, f := range forbidden {
				if tok == f {
					t.Errorf("a live run passed %q: %s", f, line)
				}
			}
		}
	}
}

func runLive(t *testing.T, opts StartOptions, job live.Job) (string, error) {
	t.Helper()
	opts.Live = &job
	var out bytes.Buffer
	err := StartEnv(&out, &out, opts)
	return out.String(), err
}

func allStarted(string) bool { return true }

func TestLiveRunGoldenBuild(t *testing.T) {
	repo, state, log, opts := liveFixture(t, runSteps)
	off := fileSize(log)
	job := live.BuildJob(knowledge.Plan{Steps: runSteps}, knowledge.ModeContainer, []live.Change{lc("bun.lock", live.CatBuild, "web")}, allStarted)
	if out, err := runLive(t, opts, job); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	assertGolden(t, "run-live-build.json", normalizedRun(t, state, 2, repo))
	d := dockerAfter(t, log, off)
	if strings.Count(d, " up -d ") != 1 || !strings.Contains(d, "--build web") || strings.Contains(d, " config ") {
		t.Errorf("a lockfile change is one build of web, no prepare:\n%s", d)
	}
	assertNoForbiddenArgs(t, d)
}

// A live rebuild names the services that changed. It says nothing about the
// others: what the last start selected stays, and so does the decision.
func TestLiveRebuildKeepsTheRecordedSelection(t *testing.T) {
	_, state, log, opts := liveFixture(t, runSteps)
	dir := onlyRunDir(t, state)
	manifest := func() *state_.Manifest {
		t.Helper()
		m, err := state_.ReadManifest(filepath.Join(dir, "manifest.json"))
		if err != nil || m == nil {
			t.Fatal(m, err)
		}
		return m
	}
	m := manifest()
	row := func(service, st, status string) string {
		return `{"Labels":"io.stackfork.root=/x,com.docker.compose.project=` + m.Project + `,com.docker.compose.service=` + service + `","State":"` + st + `","Status":"` + status + `"}`
	}
	t.Setenv("DOCKER_FAKE_PS_ALL", row("web", "running", "Up 5 minutes")+"\n"+row("db", "exited", "Exited (1) 5 minutes ago"))
	job := live.BuildJob(knowledge.Plan{Steps: runSteps}, knowledge.ModeContainer, []live.Change{lc("bun.lock", live.CatBuild, "web")}, allStarted)
	for _, selected := range [][]string{nil, {"db", "web"}} {
		m = manifest()
		m.UpServices, m.UpProfiles = selected, []string{"dev"}
		if err := state_.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
			t.Fatal(err)
		}
		off := fileSize(log)
		if out, err := runLive(t, opts, job); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if d := dockerAfter(t, log, off); !strings.Contains(d, "--build web") {
			t.Fatalf("no rebuild:\n%s", d)
		}
		if after := manifest(); !slices.Equal(after.UpServices, selected) || !slices.Equal(after.UpProfiles, []string{"dev"}) || !after.WantRunning {
			t.Errorf("recorded %v %v, want %v [dev]", after.UpServices, after.UpProfiles, selected)
		}
		inv, err := inventory.Collect(inventory.Options{NewStateBase: state, LegacyStateBase: t.TempDir()})
		if err != nil || len(inv.Instances) != 1 {
			t.Fatal(inv, err)
		}
		if in := inv.Instances[0]; in.View.Line() != "partial (db is down)" || in.ComposeRunning() {
			t.Errorf("with %v selected the branch reads %s", selected, in.View.Line())
		}
	}
}

// Every up of a plan records what the plan starts as a whole, so a run that
// fails between two of them does not hide what is still down.
func TestEveryUpOfAPlanRecordsTheWholeSelection(t *testing.T) {
	const failsAtInstall, failsAtLastUp = "DOCKER_FAKE_EXEC_EXIT=1", "DOCKER_FAKE_UP_FAIL=*--wait-timeout 180*web*"
	compose, build := lc(".agent-dev/app.compose.yaml", live.CatCompose, ""), lc("bun.lock", live.CatBuild, "web")
	noWorker, dbWeb := []string{"worker"}, []string{"db", "web"}
	for _, c := range []struct {
		name     string
		leftOut  []string      // of the last up
		changes  []live.Change // nil: start-env
		fail     string
		others   string // the containers of web and worker, "" when they have none
		selected []string
		line     string
	}{
		{"start-env fails between its ups", nil, nil, failsAtInstall, "exited", []string{"db", "web", "worker"}, "partial (web and worker are down; start failed)"},
		{"the first start fails between its ups", nil, nil, failsAtInstall, "", []string{"db", "web", "worker"}, "partial (web and worker are down; start failed)"},
		{"start-env fails between its ups, without the worker", noWorker, nil, failsAtInstall, "exited", dbWeb, "partial (web is down; start failed)"},
		{"a live run fails at its last up", noWorker, []live.Change{compose}, failsAtLastUp, "exited", dbWeb, "partial (web is down; live run failed)"},
		{"a live run with a rebuild fails at its last up", noWorker, []live.Change{compose, build}, failsAtLastUp, "exited", dbWeb, "partial (web is down; live run failed)"},
		{"a live run works, without the worker", noWorker, []live.Change{compose}, "", "exited", dbWeb, "partial (web is down)"},
		{"a live run with a rebuild works", nil, []live.Change{compose, build}, "", "exited", nil, "partial (web and worker are down)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			steps := []knowledge.Step{runSteps[0],
				{ID: "db-first", Kind: knowledge.KindComposeUp, Exclude: []string{"web", "worker"}},
				{ID: "install", Kind: knowledge.KindExec, Service: "db", Cmd: "i"},
				{ID: "up-rest", Kind: knowledge.KindComposeUp, Exclude: c.leftOut}}
			repo, state, _, opts := liveFixture(t, steps)
			if err := os.WriteFile(filepath.Join(repo, ".agent-dev", "app.compose.yaml"), []byte(strings.Replace(planCompose, "  web:\n", "  worker:\n    image: nginx\n  web:\n", 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if err := StartEnv(&out, &out, opts); err != nil { // the start before: it works
				t.Fatalf("%v\n%s", err, out.String())
			}
			path := filepath.Join(onlyRunDir(t, state), "manifest.json")
			m, err := state_.ReadManifest(path)
			if err != nil {
				t.Fatal(err)
			}
			var rows []string
			for service, status := range map[string]string{"db": "running", "web": c.others, "worker": c.others} {
				if status != "" {
					rows = append(rows, `{"Labels":"io.stackfork.root=/x,com.docker.compose.project=`+m.Project+`,com.docker.compose.service=`+service+`","State":"`+status+`","Status":""}`)
				}
			}
			t.Setenv("DOCKER_FAKE_PS_ALL", strings.Join(rows, "\n"))
			if name, value, ok := strings.Cut(c.fail, "="); ok {
				t.Setenv(name, value)
			}
			if c.changes != nil {
				job := live.BuildJob(knowledge.Plan{Steps: steps}, knowledge.ModeContainer, c.changes, allStarted)
				opts.Live = &job
			}
			if err := StartEnv(&out, &out, opts); (err != nil) != (c.fail != "") {
				t.Fatalf("%v\n%s", err, out.String())
			}
			if m, err = state_.ReadManifest(path); err != nil || !slices.Equal(m.UpServices, c.selected) || !m.WantRunning {
				t.Errorf("recorded %v %v, want %v\n%s", m.UpServices, err, c.selected, out.String())
			}
			inv, err := inventory.Collect(inventory.Options{NewStateBase: state, LegacyStateBase: t.TempDir()})
			if err != nil || len(inv.Instances) != 1 {
				t.Fatal(inv, err)
			}
			if got := inv.Instances[0].View.Line(); got != c.line {
				t.Errorf("the branch reads %s, want %s", got, c.line)
			}
		})
	}
}

// Until a stop, start-env keeps the profiles that the last start asked for, in
// every up of its plan.
func TestStartEnvKeepsTheRecordedProfiles(t *testing.T) {
	repo, state, log, _ := liveFixture(t, []knowledge.Step{runSteps[0],
		{ID: "db-first", Kind: knowledge.KindComposeUp, Exclude: []string{"web"}}, {ID: "up-all", Kind: knowledge.KindComposeUp}})
	base := []string{"--state-dir", state, "--legacy-state-dir", t.TempDir()}
	path := filepath.Join(onlyRunDir(t, state), "manifest.json")
	m, err := state_.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	m.UpProfiles = []string{"dev"}
	if err := state_.WritePrivate(path, m); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		before string
		ups    int // with the profile
		want   []string
	}{{"", 2, []string{"dev"}}, {"down", 0, nil}} {
		if c.before != "" {
			if out, e, code := runCLI(t, append(base, "--root", repo, c.before)...); code != 0 {
				t.Fatalf("%s: %d %s %s", c.before, code, out, e)
			}
		}
		off := fileSize(log)
		if out, e, code := runCLI(t, append(base, "start-env", repo)...); code != 0 {
			t.Fatalf("%d %s %s", code, out, e)
		}
		after, _ := state_.ReadManifest(path)
		d := dockerAfter(t, log, off)
		if strings.Count(d, " up -d ") != 2 || strings.Count(d, "--profile dev up -d ") != c.ups || !slices.Equal(after.UpProfiles, c.want) || len(after.UpServices) > 0 {
			t.Errorf("after %q: recorded %v %v\n%s", c.before, after.UpServices, after.UpProfiles, d)
		}
	}
}

func TestLiveRunGoldenCombined(t *testing.T) {
	repo, state, log, opts := liveFixture(t, runSteps)
	off := fileSize(log)
	changes := []live.Change{lc("docker-compose.yml", live.CatCompose, ""), lc("bun.lock", live.CatBuild, "web"), lc("db/migrations/2/m.sql", live.CatMigrations, "")}
	job := live.BuildJob(knowledge.Plan{Steps: runSteps}, knowledge.ModeContainer, changes, allStarted)
	// the compose file is a manifest input: touching it makes prepare run
	if err := os.WriteFile(repo+"/.agent-dev/app.compose.yaml", []byte(planCompose+"# edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := runLive(t, opts, job); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	assertGolden(t, "run-live-combined.json", normalizedRun(t, state, 2, repo))
	d := dockerAfter(t, log, off)
	if strings.Count(d, " up -d ") != 1 || !strings.Contains(d, " --build") {
		t.Errorf("compose and build join one up --build:\n%s", d)
	}
	if !strings.Contains(d, " exec ") || !strings.Contains(d, "sh -c m") {
		t.Errorf("the schema step must run:\n%s", d)
	}
	assertNoForbiddenArgs(t, d)
}

func TestLiveRunGoldenMigrations(t *testing.T) {
	repo, state, log, opts := liveFixture(t, runSteps)
	off := fileSize(log)
	job := live.BuildJob(knowledge.Plan{Steps: runSteps}, knowledge.ModeContainer, []live.Change{lc("db/migrations/2/m.sql", live.CatMigrations, "")}, allStarted)
	if out, err := runLive(t, opts, job); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	assertGolden(t, "run-live-migrations.json", normalizedRun(t, state, 2, repo))
	d := dockerAfter(t, log, off)
	if strings.Contains(d, " up ") || !strings.Contains(d, " exec ") {
		t.Errorf("migrations alone are an exec, no up:\n%s", d)
	}
	assertNoForbiddenArgs(t, d)
}

// A live up that finds no data volume seeds, as a Start does (UpAndSeed's
// rule); one that finds the data does not.
func TestLiveRunSeedKeepsItsRule(t *testing.T) {
	for _, tc := range []struct{ volumeExit, want string }{{"1", "seed=succeeded"}, {"0", "seed=skipped:data already exists"}} {
		t.Run("volume exit "+tc.volumeExit, func(t *testing.T) {
			repo, state, _, opts := liveFixture(t, runSteps)
			t.Setenv("DOCKER_FAKE_VOLUME_EXIT", tc.volumeExit)
			os.WriteFile(repo+"/.agent-dev/app.compose.yaml", []byte(planCompose+"# edited\n"), 0o644) // prepare runs again
			mf := filepath.Join(onlyRunDir(t, state), "manifest.json")
			m, _ := state_.ReadManifest(mf)
			m.Seeded = nil // the first Start decided; a new database leaves the decision open
			if err := state_.WritePrivate(mf, m); err != nil {
				t.Fatal(err)
			}
			job := live.BuildJob(knowledge.Plan{Steps: runSteps}, knowledge.ModeContainer, []live.Change{lc("docker-compose.yml", live.CatCompose, "")}, allStarted)
			if out, err := runLive(t, opts, job); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			r, _ := runs.Get(onlyRunDir(t, state), 2)
			if got := stepStates(r); !strings.Contains(got, tc.want) {
				t.Fatalf("%s", got)
			}
		})
	}
}

func TestLiveRunNeverRunsHostSteps(t *testing.T) {
	_, _, _, opts := liveFixture(t, runSteps)
	opts.Mode = knowledge.ModeHybrid
	started := func(s string) bool { return s != "web" }
	job := live.BuildJob(knowledge.Plan{Steps: runSteps}, knowledge.ModeHybrid, []live.Change{lc("docker-compose.yml", live.CatCompose, "")}, started)
	called := false
	old := lifecycle.HostStart
	lifecycle.HostStart = func(io.Writer, io.Writer, []string, string, string, knowledge.Step) error { called = true; return nil }
	defer func() { lifecycle.HostStart = old }()
	base := []string{"--state-dir", opts.NewStateBase, "--legacy-state-dir", t.TempDir()}
	if _, e, code := runCLI(t, append(base, "--root", opts.Checkout, "plan", "--trust")...); code != 0 {
		t.Fatal(e)
	}
	if out, err := runLive(t, opts, job); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if called {
		t.Fatal("a live run started a host step")
	}
}

// Live mode runs no host command: a changed migration file lists the host
// migrate as skipped, with the reason, and calls no HostExec.
func TestLiveRunSkipsHostExecSteps(t *testing.T) {
	steps := []knowledge.Step{
		{ID: "prepare", Kind: knowledge.KindPrepare, Args: []string{"-f", ".agent-dev/app.compose.yaml"}},
		{ID: "up", Kind: knowledge.KindComposeUp},
		hostStep("migrate", knowledge.OnceSchema, "bun run db:migrate", ""),
		hostStep("seed", knowledge.OnceData, "bun run db:seed", ""),
	}
	calls := stubHostExec(t, 0)
	root, state := reposEnv(t)
	repo := planRepo(t, root, steps)
	installFakeDocker(t)
	t.Setenv("DOCKER_FAKE_VOLUME_EXIT", "0")
	base := []string{"--state-dir", state, "--legacy-state-dir", t.TempDir()}
	runCLI(t, append(base, "--root", repo, "plan", "--trust")...)
	if out, e, code := runCLI(t, append(base, "start-env", repo)...); code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
	before := len(*calls)
	opts := StartOptions{Checkout: repo, NewStateBase: state, LegacyStateBase: t.TempDir(), Mode: knowledge.ModeContainer}
	job := live.BuildJob(knowledge.Plan{Steps: steps}, knowledge.ModeContainer, []live.Change{lc("db/migrations/2/m.sql", live.CatMigrations, "")}, allStarted)
	if out, err := runLive(t, opts, job); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(*calls) != before {
		t.Fatalf("a live run ran a host command: %v", *calls)
	}
	r, err := runs.Get(onlyRunDir(t, state), 2)
	if err != nil {
		t.Fatal(err)
	}
	const reason = "runs on the host; live mode runs no host command; run stackfork start-env"
	if got := stepStates(r); !strings.Contains(got, "migrate=skipped:"+reason) {
		t.Fatalf("%s", got)
	}
	assertGolden(t, "run-live-host-exec.json", normalizedRun(t, state, 2, repo))
}

// A live compose change on a new volume would seed; with the data step on the
// host, no seed runs (live runs no host command) and the run says it was skipped.
func TestLiveRunNewVolumeSkipsAHostSeed(t *testing.T) {
	steps := []knowledge.Step{
		{ID: "prepare", Kind: knowledge.KindPrepare, Args: []string{"-f", ".agent-dev/app.compose.yaml"}},
		{ID: "up", Kind: knowledge.KindComposeUp},
		hostStep("seed", knowledge.OnceData, "bun run db:seed", ""),
	}
	calls := stubHostExec(t, 0)
	root, state := reposEnv(t)
	repo := planRepo(t, root, steps)
	installFakeDocker(t)
	base := []string{"--state-dir", state, "--legacy-state-dir", t.TempDir()}
	runCLI(t, append(base, "--root", repo, "plan", "--trust")...)
	t.Setenv("DOCKER_FAKE_VOLUME_EXIT", "0")
	if out, e, code := runCLI(t, append(base, "start-env", repo)...); code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
	before := len(*calls)
	t.Setenv("DOCKER_FAKE_VOLUME_EXIT", "1") // the volume is new
	os.WriteFile(repo+"/.agent-dev/app.compose.yaml", []byte(planCompose+"# edited\n"), 0o644)
	mf := filepath.Join(onlyRunDir(t, state), "manifest.json")
	m, _ := state_.ReadManifest(mf)
	m.Seeded = nil // a new database leaves the decision open
	if err := state_.WritePrivate(mf, m); err != nil {
		t.Fatal(err)
	}
	opts := StartOptions{Checkout: repo, NewStateBase: state, LegacyStateBase: t.TempDir(), Mode: knowledge.ModeContainer}
	job := live.BuildJob(knowledge.Plan{Steps: steps}, knowledge.ModeContainer, []live.Change{lc("docker-compose.yml", live.CatCompose, "")}, allStarted)
	out, err := runLive(t, opts, job)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(*calls) != before {
		t.Fatalf("a live run ran a host command: %v", *calls)
	}
	r, _ := runs.Get(onlyRunDir(t, state), 2)
	if got := stepStates(r); !strings.Contains(got, "seed=skipped:"+live.HostSkipReason) {
		t.Fatalf("%s", got)
	}
}
