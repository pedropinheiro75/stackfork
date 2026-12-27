package inventory

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// startListener binds a free loopback port and holds it for the test's
// duration, so a "busy recorded port" scenario has a real, externally-held
// port to detect.
func startListener(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// installFakeDocker puts a fake `docker` first on PATH: `docker ps --all
// ...` prints $DOCKER_FAKE_PS (JSON lines), `docker inspect ...` (the
// proxy's IsRunning probe) reports $DOCKER_FAKE_PROXY_RUNNING (default
// "false"), everything else succeeds silently.
func installFakeDocker(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := `#!/bin/sh
if [ "$1" = "ps" ]; then
  printf '%s' "$DOCKER_FAKE_PS"
  exit 0
fi
if [ "$1" = "inspect" ]; then
  case " $* " in
    *"State.Health.Log"*) shift; shift; shift; for id in "$@"; do printf '%s %s\n' "$id" "$DOCKER_FAKE_HEALTH_LOG"; done; exit 0 ;;
  esac
  printf '%s' "${DOCKER_FAKE_PROXY_RUNNING:-false}"
  exit 0
fi
exit 0
`
	testsupport.FakeExe(t, filepath.Join(dir, "docker"), script)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// gitRepo creates a repo with one commit on the given branch, so
// branchExists's `git show-ref` finds it.
func gitRepo(t *testing.T, branch string) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", branch)
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "test")
	run("config", "commit.gpgsign", "false") // never wait on this machine's commit-signing agent for a throwaway fixture repo
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("add", "f")
	run("commit", "-q", "-m", "init")
	return dir
}

// writeInstance writes manifest.json and compose.json for one instance
// under base/project.
// writeInstance writes a synthetic manifest.json + compose.json.
// declaredPorts optionally lists each service's declared target ports (the
// snapshot's own "ports" entries, task 3.6: an endpoint is built from these
// whether or not the service is currently running), keyed by service name;
// nil/missing means that service declares no ports.
func writeInstance(t *testing.T, base, project, root, branch string, services []string, ports []state.PortAlloc, declaredPorts ...map[string][]int) {
	t.Helper()
	dir := filepath.Join(base, project)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	m := &state.Manifest{
		Project: project, Root: root, Branch: branch, Hostname: project + ".localhost",
		Files: []string{"compose.yaml"}, Inputs: map[string]string{}, Ports: ports,
	}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	var byService map[string][]int
	if len(declaredPorts) > 0 {
		byService = declaredPorts[0]
	}
	svcMap := map[string]interface{}{}
	for _, s := range services {
		svc := map[string]interface{}{}
		if targets := byService[s]; len(targets) > 0 {
			var portsList []interface{}
			for _, target := range targets {
				portsList = append(portsList, map[string]interface{}{
					"target": json.Number(strconv.Itoa(target)), "protocol": "tcp",
				})
			}
			svc["ports"] = portsList
		}
		svcMap[s] = svc
	}
	config := map[string]interface{}{"services": svcMap}
	if err := state.WritePrivate(filepath.Join(dir, "compose.json"), config); err != nil {
		t.Fatal(err)
	}
}

func psLine(t *testing.T, project, service, state, status, ports string) string {
	t.Helper()
	labels := "com.docker.compose.project=" + project + ",com.docker.compose.service=" + service +
		",io.stackfork.root=/x"
	row := map[string]string{"Labels": labels, "State": state, "Status": status, "Ports": ports}
	b, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestVolumeCopyBlockers(t *testing.T) {
	installFakeDocker(t)
	rows := strings.Join([]string{
		psLine(t, "a", "db", "paused", "", ""),
		psLine(t, "a", "app", "exited", "", ""),
		psLine(t, "b", "db", "restarting", "", ""),
		psLine(t, "c", "db", "running", "", ""),
		psLine(t, "d", "db", "created", "", ""),
		psLine(t, "e", "db", "exited", "", ""),
		`{"Labels":"","State":"running"}`,
	}, "\n")
	t.Setenv("DOCKER_FAKE_PS", rows)
	blocked, err := VolumeCopyBlockers()
	if err != nil || len(blocked) != 3 || !blocked["a"] || !blocked["b"] || !blocked["c"] {
		t.Fatalf("volume copy blockers: %v, %v", blocked, err)
	}
	for _, extra := range []string{"{", "null", `{"State":"running"}`, `{"Labels":"io.stackfork.root=/x"}`} {
		t.Setenv("DOCKER_FAKE_PS", rows+"\n"+extra)
		if _, err := VolumeCopyBlockers(); err == nil {
			t.Errorf("accepted incomplete inventory: %s", extra)
		}
		// A dump restore still needs a running service. Partial inventory
		// remains useful for that check and the dashboard.
		running, err := RunningProjects()
		if err != nil || len(running) != 1 || !running["c"] {
			t.Fatalf("running projects: %v, %v", running, err)
		}
	}
}

func TestCollectStates(t *testing.T) {
	installFakeDocker(t)
	newBase := t.TempDir()
	legacyBase := t.TempDir()

	running := gitRepo(t, "main")
	partial := gitRepo(t, "main")
	stopped := gitRepo(t, "main")
	missingBranch := gitRepo(t, "main")
	missingCheckout := filepath.Join(t.TempDir(), "gone")

	webDBPorts := map[string][]int{"web": {3000}, "db": {5432}}
	writeInstance(t, newBase, "sf-running-1", running, "main", []string{"web", "db"}, nil, webDBPorts)
	writeInstance(t, newBase, "sf-partial-2", partial, "main", []string{"web", "db"}, nil, webDBPorts)
	writeInstance(t, newBase, "sf-stopped-3", stopped, "main", []string{"web"}, nil)
	writeInstance(t, newBase, "sf-missingbranch-4", missingBranch, "gone-branch", []string{"web"}, nil)
	writeInstance(t, newBase, "sf-missingcheckout-5", missingCheckout, "main", []string{"web"}, nil)
	if err := os.MkdirAll(filepath.Join(newBase, "sf-unknown-6"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newBase, "sf-unknown-6", "manifest.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	legacyRoot := gitRepo(t, "main")
	writeInstance(t, legacyBase, "idv-legacy-7", legacyRoot, "main", []string{"web"}, nil)

	psLines := []string{
		psLine(t, "sf-running-1", "web", "running", "Up 1 minute (healthy)", "127.0.0.1:20001->3000/tcp"),
		psLine(t, "sf-running-1", "db", "running", "Up 1 minute", "127.0.0.1:20002->5432/tcp"),
		psLine(t, "sf-partial-2", "web", "running", "Up 1 minute", "127.0.0.1:20003->3000/tcp"),
		psLine(t, "sf-partial-2", "db", "exited", "Exited (0) 1 minute ago", ""),
		psLine(t, "idv-legacy-7", "web", "running", "Up 1 minute", "127.0.0.1:20004->3000/tcp"),
	}
	t.Setenv("DOCKER_FAKE_PS", strings.Join(psLines, "\n")+"\n")

	inv, err := Collect(Options{NewStateBase: newBase, LegacyStateBase: legacyBase, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if !inv.Docker.Reachable {
		t.Fatalf("expected docker reachable, got %+v", inv.Docker)
	}
	if len(inv.Instances) != 7 {
		t.Fatalf("expected 7 instances, got %d: %+v", len(inv.Instances), inv.Instances)
	}

	byProject := map[string]Instance{}
	for _, i := range inv.Instances {
		byProject[i.Project] = i
	}

	if got := byProject["sf-running-1"].State; got != StateRunning {
		t.Errorf("running: expected state %q, got %q", StateRunning, got)
	}
	if eps := byProject["sf-running-1"].Services; len(eps) != 2 {
		t.Errorf("running: expected 2 services, got %+v", eps)
	} else {
		for _, s := range eps {
			if s.Name == "web" {
				if s.Health != "healthy" {
					t.Errorf("web: expected health healthy, got %q", s.Health)
				}
				if len(s.Endpoints) != 1 || s.Endpoints[0].Scheme != "http" {
					t.Errorf("web: expected one http endpoint, got %+v", s.Endpoints)
				}
			}
		}
	}

	if got := byProject["sf-partial-2"].State; got != StatePartial {
		t.Errorf("partial: expected state %q, got %q", StatePartial, got)
	}
	if got := byProject["sf-stopped-3"].State; got != StateStopped {
		t.Errorf("stopped: expected state %q, got %q", StateStopped, got)
	}
	if got := byProject["sf-missingbranch-4"].State; got != StateMissingBranch {
		t.Errorf("missing-branch: expected state %q, got %q", StateMissingBranch, got)
	}
	if got := byProject["sf-missingcheckout-5"].State; got != StateMissingCheckout {
		t.Errorf("missing-checkout: expected state %q, got %q", StateMissingCheckout, got)
	}
	if got := byProject["sf-unknown-6"].State; got != StateUnknown {
		t.Errorf("unknown: expected state %q, got %q", StateUnknown, got)
	}
	if len(byProject["sf-unknown-6"].Warnings) == 0 {
		t.Errorf("unknown: expected a warning")
	}
	legacy := byProject["idv-legacy-7"]
	if !legacy.Legacy {
		t.Errorf("legacy: expected Legacy=true")
	}
	if legacy.State != StateRunning {
		t.Errorf("legacy: expected state %q, got %q", StateRunning, legacy.State)
	}
}

func TestCollectKnowledgeStale(t *testing.T) {
	installFakeDocker(t)
	newBase := t.TempDir()
	root := gitRepo(t, "main")
	writeInstance(t, newBase, "sf-knowledge-1", root, "main", []string{"web"}, nil)

	trackedFile := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(trackedFile, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sha, err := state.SHA256File(trackedFile)
	if err != nil {
		t.Fatal(err)
	}
	k := &knowledge.Knowledge{
		Schema: knowledge.CurrentSchema, Status: knowledge.StatusVerified,
		Inputs:       []knowledge.Input{{Path: "compose.yaml", SHA256: sha}},
		Verification: &knowledge.Verification{Date: "2026-09-20"},
	}
	k.Verification.RecipeHash, k.Verification.RunID, k.Verification.Mode = k.Plan.ExecutionHash(), 1, knowledge.ModeContainer
	if err := k.Save(filepath.Join(root, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_FAKE_PS", "")

	inv, err := Collect(Options{NewStateBase: newBase, LegacyStateBase: t.TempDir(), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	var inst Instance
	for _, i := range inv.Instances {
		if i.Project == "sf-knowledge-1" {
			inst = i
		}
	}
	if inst.Knowledge == nil || inst.Knowledge.Status != knowledge.StatusVerified {
		t.Fatalf("expected verified knowledge, got %+v", inst.Knowledge)
	}

	// Change the tracked input: verified knowledge should now read as stale.
	if err := os.WriteFile(trackedFile, []byte("services: {changed: true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inv, err = Collect(Options{NewStateBase: newBase, LegacyStateBase: t.TempDir(), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range inv.Instances {
		if i.Project == "sf-knowledge-1" {
			inst = i
		}
	}
	if inst.Knowledge == nil || inst.Knowledge.Status != knowledge.StatusStale {
		t.Fatalf("expected stale knowledge, got %+v", inst.Knowledge)
	}
	if len(inst.Knowledge.ChangedFiles) != 1 || inst.Knowledge.ChangedFiles[0] != "compose.yaml" {
		t.Fatalf("expected changed file %q (relative to root, as stored - task 13.7/committed-knowledge portability), got %+v", "compose.yaml", inst.Knowledge.ChangedFiles)
	}
	foundWarning := false
	for _, w := range inst.Warnings {
		if strings.Contains(w, "stale") {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatalf("expected a stale-knowledge warning, got %+v", inst.Warnings)
	}
}

func TestCollectBusyPortWarning(t *testing.T) {
	installFakeDocker(t)
	newBase := t.TempDir()
	root := gitRepo(t, "main")
	writeInstance(t, newBase, "sf-busy-1", root, "main", []string{"web"},
		[]state.PortAlloc{{Service: "web", Target: 3000, Host: startListener(t)}})

	// No container for sf-busy-1 in `docker ps`, so its recorded port
	// isn't "owned" by its own containers; bind it externally to simulate
	// something else holding it.
	inv, err := Collect(Options{NewStateBase: newBase, LegacyStateBase: t.TempDir(), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	var inst Instance
	for _, i := range inv.Instances {
		if i.Project == "sf-busy-1" {
			inst = i
		}
	}
	found := false
	for _, w := range inst.Warnings {
		if strings.Contains(w, "reassign-ports") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected a busy-port warning, got %+v", inst.Warnings)
	}
}

func TestOptionalProfileServicesAreNotStopped(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	root := gitRepo(t, "main")
	writeInstance(t, base, "sf-opt-1", root, "main", []string{"web", "db", "nginx", "playwright", "worker"}, nil)
	cfg := map[string]interface{}{"services": map[string]interface{}{
		"web": map[string]interface{}{}, "db": map[string]interface{}{}, "worker": map[string]interface{}{},
		"nginx":      map[string]interface{}{"profiles": []interface{}{"proxy"}},
		"playwright": map[string]interface{}{"profiles": []interface{}{"e2e"}},
	}}
	if err := state.WritePrivate(filepath.Join(base, "sf-opt-1", "compose.json"), cfg); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_FAKE_PS", strings.Join([]string{
		psLine(t, "sf-opt-1", "web", "running", "Up 1 minute", ""),
		psLine(t, "sf-opt-1", "db", "running", "Up 1 minute", ""),
	}, "\n")+"\n")
	inv, err := Collect(Options{NewStateBase: base, LegacyStateBase: t.TempDir(), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	inst := inv.Instances[0]
	got := map[string]string{}
	for _, s := range inst.Services {
		got[s.Name] = s.State
	}
	for _, n := range []string{"nginx", "playwright", "worker"} {
		if got[n] != ServiceOptional {
			t.Errorf("%s: want optional, got %q", n, got[n])
		}
	}
	if inst.State != StateRunning {
		t.Errorf("instance %q, want running", inst.State)
	}
	if len(inst.Warnings) != 0 {
		t.Errorf("unexpected warnings %v", inst.Warnings)
	}

	// an exited container is still a real stop, and makes the instance partial
	t.Setenv("DOCKER_FAKE_PS", strings.Join([]string{
		psLine(t, "sf-opt-1", "web", "running", "Up 1 minute", ""),
		psLine(t, "sf-opt-1", "db", "exited", "Exited (1) 1 minute ago", ""),
	}, "\n")+"\n")
	inv, _ = Collect(Options{NewStateBase: base, LegacyStateBase: t.TempDir(), Version: "test"})
	if inv.Instances[0].State != StatePartial || len(inv.Instances[0].Warnings) == 0 {
		t.Errorf("exited db: state %q warnings %v", inv.Instances[0].State, inv.Instances[0].Warnings)
	}

	// nothing running: profile services stay optional, the rest are stopped
	t.Setenv("DOCKER_FAKE_PS", "")
	inv, _ = Collect(Options{NewStateBase: base, LegacyStateBase: t.TempDir(), Version: "test"})
	for _, s := range inv.Instances[0].Services {
		want := StateStopped
		if s.Name == "nginx" || s.Name == "playwright" {
			want = ServiceOptional
		}
		if s.State != want {
			t.Errorf("down: %s is %q, want %q", s.Name, s.State, want)
		}
	}
	if inv.Instances[0].State != StateStopped {
		t.Errorf("down: instance %q", inv.Instances[0].State)
	}
}

func TestSeedWarningOnlyWhenASeedFailed(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	root := gitRepo(t, "main")
	if err := os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"scripts":{"db:seed":"bun scripts/seed"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeInstance(t, base, "sf-seed-1", root, "main", []string{"web"}, nil)
	mp := filepath.Join(base, "sf-seed-1", "manifest.json")
	set := func(once string, seeded *bool) Instance {
		m, _ := state.ReadManifest(mp)
		m.SeedOnce, m.Seeded = once, seeded
		if err := state.WritePrivate(mp, m); err != nil {
			t.Fatal(err)
		}
		inv, _ := Collect(Options{NewStateBase: base, LegacyStateBase: t.TempDir(), Version: "test"})
		return inv.Instances[0]
	}
	f, tr := false, true
	run := "stackfork --instance sf-seed-1 seed"
	if i := set("", nil); i.SeedCommand != "" || i.SeedForce != "" {
		t.Errorf("an existing instance (no seed fields) must show nothing: %+v", i)
	}
	if i := set("", &tr); i.SeedCommand != "" {
		t.Errorf("seeded: %+v", i)
	}
	if i := set("", &f); i.SeedCommand != run || i.SeedForce != run+" --force" {
		t.Errorf("failed (auto): %+v", i)
	}
	// a run in progress has not reached (or finished) its seed yet
	if l, err := state.AcquireLock(filepath.Join(base, "sf-seed-1", ".run.lock")); err == nil {
		i := set("", &f)
		l.Release()
		if i.SeedCommand != "" {
			t.Errorf("a seed of a run in progress did not fail: %+v", i)
		}
	} else {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(base, "sf-seed-1", state.SeedLog), []byte("$ seed\nerror: duplicate key\n    at x (y.js:1)\n"), 0o600)
	if i := set("", &f); i.SeedDone != run+" --mark-done" || i.SeedError != "$ seed\nerror: duplicate key" {
		t.Errorf("failed with log: %+v", i)
	}
	if i := set("bun run db:seed", &f); i.SeedCommand != run {
		t.Errorf("failed (recorded): %+v", i)
	}
	if i := set("none", &f); i.SeedCommand != "" {
		t.Errorf("never seed must not warn: %+v", i)
	}
}

// psRow is a `docker ps --format json` line with an id, a name and extra labels.
func psRow(t *testing.T, project, service, name, state, status string, oneoff bool) string {
	t.Helper()
	labels := "com.docker.compose.project=" + project + ",com.docker.compose.service=" + service + ",io.stackfork.root=/x"
	if oneoff {
		labels += ",com.docker.compose.oneoff=True"
	} else {
		labels += ",com.docker.compose.oneoff=False"
	}
	b, _ := json.Marshal(map[string]string{"ID": "id-" + name, "Names": name, "Labels": labels, "State": state, "Status": status})
	return string(b)
}

func collectOne(t *testing.T, base string) Instance {
	t.Helper()
	inv, err := Collect(Options{NewStateBase: base, LegacyStateBase: t.TempDir(), Version: "test"})
	if err != nil || len(inv.Instances) != 1 {
		t.Fatalf("%v %+v", err, inv.Instances)
	}
	return inv.Instances[0]
}

func svcStates(i Instance) map[string]string {
	m := map[string]string{}
	for _, s := range i.Services {
		m[s.Name] = s.State + "/" + s.Health
	}
	return m
}

func TestUnhealthyServicesAreGroupedAndTimeoutIsNamed(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	root := gitRepo(t, "main")
	writeInstance(t, base, "sf-311", root, "main", []string{"app", "db", "nginx"}, nil)
	t.Setenv("DOCKER_FAKE_HEALTH_LOG", `[{"Output":"old"},{"Output":"pg_isready: Health check exceeded timeout (3s)\n"}]`)
	t.Setenv("DOCKER_FAKE_PS", strings.Join([]string{
		psRow(t, "sf-311", "app", "sf-311-app-1", "running", "Up 17 hours (unhealthy)", false),
		psRow(t, "sf-311", "db", "sf-311-db-1", "running", "Up 18 hours (unhealthy)", false),
		psRow(t, "sf-311", "nginx", "sf-311-nginx-1", "running", "Up 18 hours", false),
	}, "\n")+"\n")
	i := collectOne(t, base)
	want := "app, db unhealthy: health check timing out (Docker may be overloaded or the service is slow to answer) - try `stackfork restart app db`"
	if len(i.Warnings) != 1 || i.Warnings[0] != want {
		t.Fatalf("warnings %q", i.Warnings)
	}
	if st := svcStates(i); st["app"] != "running/unhealthy" || st["db"] != "running/unhealthy" || st["nginx"] != "running/" {
		t.Fatalf("states %v", st)
	}
}

func TestOtherHealthFailureShowsRedactedLastLine(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	writeInstance(t, base, "sf-1", gitRepo(t, "main"), "main", []string{"db"}, nil)
	t.Setenv("DOCKER_FAKE_HEALTH_LOG", `[{"Output":"warming up\nFATAL: password=hunter2 rejected "}]`)
	t.Setenv("DOCKER_FAKE_PS", psRow(t, "sf-1", "db", "sf-1-db-1", "running", "Up 1 minute (unhealthy)", false)+"\n")
	w := collectOne(t, base).Warnings
	if len(w) != 1 || !strings.Contains(w[0], "FATAL: password=*** rejected") || strings.Contains(w[0], "hunter2") {
		t.Fatalf("warnings %q", w)
	}
}

func TestCreatedIsNotStartedNotOptionalAndOneOffsAreSeparate(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	root := gitRepo(t, "main")
	writeInstance(t, base, "sf-312", root, "main", []string{"app", "db", "nginx"}, nil)
	t.Setenv("DOCKER_FAKE_HEALTH_LOG", `[{"Output":"Health check exceeded timeout (3s)"}]`)
	t.Setenv("DOCKER_FAKE_PS", strings.Join([]string{
		psRow(t, "sf-312", "db", "sf-312-db-1", "running", "Up 1 hour (unhealthy)", false),
		psRow(t, "sf-312", "app", "sf-312-app-1", "created", "Created", false),
		psRow(t, "sf-312", "nginx", "sf-312-nginx-1", "created", "Created", false),
		psRow(t, "sf-312", "app", "sf-312-app-run-44991bcf731a", "running", "Up 12 minutes (unhealthy)", true),
		psRow(t, "sf-312", "app", "sf-312-app-run-fc1dbee3e9d1", "created", "Created", true),
	}, "\n")+"\n")
	i := collectOne(t, base)
	if st := svcStates(i); st["app"] != "not-started/" || st["nginx"] != "not-started/" || st["db"] != "running/unhealthy" {
		t.Fatalf("states %v", st)
	}
	if i.State != StatePartial {
		t.Errorf("instance %q, want partial (not-started counts)", i.State)
	}
	if len(i.Warnings) != 2 || !strings.Contains(i.Warnings[0], "db unhealthy") || i.Warnings[1] != "app, nginx not started - run `stackfork up`" {
		t.Fatalf("warnings %q", i.Warnings)
	}
	if i.OneOffRunning != 1 || i.OneOffLeftover != 1 || i.OneOffCleanup != "docker rm sf-312-app-run-fc1dbee3e9d1" {
		t.Fatalf("one-offs %+v", i)
	}
}

// An environment runs with any container that does: of a service, of `compose run`, or left in
// a checkout that is gone.
func TestRunsWithAnyContainer(t *testing.T) {
	installFakeDocker(t)
	base, root := t.TempDir(), gitRepo(t, "main")
	writeInstance(t, base, "sf-a", root, "main", []string{"app"}, nil)
	for _, c := range []struct {
		row  []string
		want bool
	}{
		{nil, false},
		{[]string{psRow(t, "sf-a", "app", "sf-a-app-1", "exited", "Exited (0)", false)}, false},
		{[]string{psRow(t, "sf-a", "app", "sf-a-app-1", "running", "Up 1 hour", false)}, true},
		{[]string{psRow(t, "sf-a", "app", "sf-a-app-1", "exited", "Exited (0)", false), psRow(t, "sf-a", "app", "sf-a-app-run-1", "running", "Up 1 hour", true)}, true},
		{[]string{psRow(t, "sf-a", "not-in-the-files", "sf-a-old-1", "running", "Up 1 hour", false)}, true},
	} {
		t.Setenv("DOCKER_FAKE_PS", strings.Join(c.row, "\n")+"\n")
		if i := collectOne(t, base); i.Runs != c.want {
			t.Errorf("%q: %v", c.row, i.Runs)
		}
	}
	t.Setenv("DOCKER_FAKE_PS", psRow(t, "sf-a", "app", "sf-a-app-1", "running", "Up 1 hour", false)+"\n")
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if i := collectOne(t, base); i.State != StateMissingCheckout || !i.Runs {
		t.Errorf("%s, runs %v", i.State, i.Runs)
	}
}

// A local app runs too, also one of a checkout that is gone.
func TestALocalAppRuns(t *testing.T) {
	installFakeDocker(t)
	base, root := t.TempDir(), gitRepo(t, "main")
	writeInstance(t, base, "sf-a", root, "main", []string{"app"}, nil)
	started, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	mine := state.HostProc{PID: os.Getpid(), StartedAt: started, Cmdline: os.Args}
	starting := mine
	starting.Port = 1 // nothing answers there
	path := filepath.Join(base, "sf-a", "manifest.json")
	with := func(proc state.HostProc) Instance {
		t.Helper()
		m, err := state.ReadManifest(path)
		if err != nil {
			t.Fatal(err)
		}
		m.HostProcs = map[string]state.HostProc{"web": proc}
		if err := state.WritePrivate(path, m); err != nil {
			t.Fatal(err)
		}
		return collectOne(t, base)
	}
	for what, c := range map[string]struct {
		proc state.HostProc
		want bool
	}{"runs": {mine, true}, "starts": {starting, true}, "ended": {state.HostProc{PID: os.Getpid(), StartedAt: "1970-01-01T00:00:00Z"}, false}} {
		if i := with(c.proc); i.AppRuns != c.want || i.Runs {
			t.Errorf("%s: %v, and a container %v", what, i.AppRuns, i.Runs)
		}
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	if i := with(mine); i.State != StateMissingCheckout || !i.AppRuns {
		t.Errorf("%s, runs %v", i.State, i.AppRuns)
	}
}

func TestCreatedServiceWaitingForAStartingDependencyIsNotAnAlarm(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	root := gitRepo(t, "main")
	writeInstance(t, base, "sf-w", root, "main", []string{"app", "nginx", "worker"}, nil)
	cfg := map[string]interface{}{"services": map[string]interface{}{
		"app":    map[string]interface{}{},
		"nginx":  map[string]interface{}{"depends_on": map[string]interface{}{"app": map[string]interface{}{"condition": "service_healthy"}}},
		"worker": map[string]interface{}{},
	}}
	if err := state.WritePrivate(filepath.Join(base, "sf-w", "compose.json"), cfg); err != nil {
		t.Fatal(err)
	}
	ps := func(appStatus string) {
		t.Setenv("DOCKER_FAKE_PS", strings.Join([]string{
			psRow(t, "sf-w", "app", "sf-w-app-1", "running", appStatus, false),
			psRow(t, "sf-w", "nginx", "sf-w-nginx-1", "created", "Created", false),
			psRow(t, "sf-w", "worker", "sf-w-worker-1", "created", "Created", false),
		}, "\n")+"\n")
	}
	ps("Up 1 minute (health: starting)")
	i := collectOne(t, base)
	st := svcStates(i)
	if st["nginx"] != "waiting/" || st["worker"] != "not-started/" {
		t.Fatalf("states %v", st)
	}
	if i.State != StatePartial {
		t.Errorf("instance %q", i.State)
	}
	if len(i.Warnings) != 2 || i.Warnings[0] != "nginx waiting for app to become healthy" || i.Warnings[1] != "worker not started - run `stackfork up`" {
		t.Fatalf("warnings %q", i.Warnings)
	}
	if w := i.Services[1].WaitingFor; len(w) != 1 || w[0] != "app" {
		t.Fatalf("waiting_for %v", w)
	}
	// once the dependency is up, a service still never started IS a problem
	ps("Up 2 minutes (healthy)")
	if st := svcStates(collectOne(t, base)); st["nginx"] != "not-started/" {
		t.Fatalf("states %v", st)
	}
}

func TestRelRoot(t *testing.T) {
	main := t.TempDir()
	if err := os.Mkdir(filepath.Join(main, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	loose := t.TempDir()
	home, _ := os.UserHomeDir()
	for root, want := range map[string]string{
		main:                                  "main checkout",
		main + "/.worktrees/feature-login":    ".worktrees/feature-login",
		loose:                                 loose,
		filepath.Join(home, "nowhere", "app"): "~/nowhere/app",
	} {
		if got := relRoot(root); got != want {
			t.Errorf("relRoot(%q) = %q, want %q", root, got, want)
		}
	}
}

func TestAppName(t *testing.T) {
	parent := t.TempDir()
	main := filepath.Join(parent, "acme-web")
	wt := filepath.Join(parent, "elsewhere", "feat")
	for _, d := range []string{filepath.Join(main, ".git", "worktrees", "feat"), wt} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitfile := "gitdir: " + filepath.Join(main, ".git", "worktrees", "feat") + "\n"
	if err := os.WriteFile(filepath.Join(wt, ".git"), []byte(gitfile), 0o644); err != nil {
		t.Fatal(err)
	}
	for root, want := range map[string]string{
		main:                             "acme-web",
		main + "/.worktrees/328-add-x":   "acme-web",
		wt:                               "acme-web",
		t.TempDir():                      "",
		filepath.Join(parent, "missing"): "",
	} {
		if got := appName(root); got != want {
			t.Errorf("appName(%q) = %q, want %q", root, got, want)
		}
	}
}

func TestInventoryListsHostProcessAsService(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	root := gitRepo(t, "main")
	writeInstance(t, base, "sf-hostrow-1", root, "main", []string{"db"}, nil)
	mp := filepath.Join(base, "sf-hostrow-1", "manifest.json")
	m, err := state.ReadManifest(mp)
	if err != nil {
		t.Fatal(err)
	}
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	port := startListener(t)
	m.HostProcs = map[string]state.HostProc{
		"app":  {PID: os.Getpid(), StartedAt: start, Cmdline: os.Args, Port: port},
		"gone": {PID: 999999, StartedAt: "1970-01-01T00:00:00Z", Cmdline: []string{"x"}, Port: 40999},
	}
	if err := state.WritePrivate(mp, m); err != nil {
		t.Fatal(err)
	}
	inst := collectOne(t, base)
	got := map[string]Service{}
	for _, s := range inst.Services {
		got[s.Name] = s
	}
	app, gone := got["host:app"], got["host:gone"]
	if app.Label != "app" || app.Kind != "host" || app.State != "running" || app.Image != "host" {
		t.Fatalf("app: %+v", app)
	}
	want := "http://sf-hostrow-1.localhost:" + strconv.Itoa(port)
	if len(app.Endpoints) != 1 || app.Endpoints[0].URL != want {
		t.Errorf("app endpoints %+v, want %s", app.Endpoints, want)
	}
	if gone.Kind != "host" || gone.State != "exited" {
		t.Errorf("gone: %+v", gone)
	}
	// stopped containers with a host app still running: partial
	if inst.State != StatePartial {
		t.Errorf("a live host app beside stopped containers makes it partial, got %s", inst.State)
	}
}

func TestSleepingHostInventorySkipsDaemon(t *testing.T) {
	base := t.TempDir()
	root := gitRepo(t, "main")
	writeInstance(t, base, "sf-test", root, "main", []string{"web"}, nil)
	dir := filepath.Join(base, "sf-test")
	state.SetWantRunning(dir, true)
	if err := (state.Idle{Minutes: 30, Containers: []string{"id"}}).Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(base, "proxy"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := state.WritePrivate(filepath.Join(base, "proxy", "host.json"), struct{}{}); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	t.Setenv("MARK", filepath.Join(bin, "called"))
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\necho called > \"$MARK\"\nexit 1\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	opts := Options{NewStateBase: base, LegacyStateBase: t.TempDir()}
	inv, err := Collect(opts)
	if err != nil || !inv.Docker.Deferred || len(inv.Instances) != 1 || !inv.Instances[0].Sleeping {
		t.Fatalf("deferred=%t, %v", inv.Docker.Deferred, err)
	}
	if _, err := os.Stat(os.Getenv("MARK")); !os.IsNotExist(err) {
		t.Fatal("queried Docker")
	}
	writeInstance(t, base, "sf-down", gitRepo(t, "main"), "main", []string{"db"}, nil)
	stopped := filepath.Join(base, "sf-down")
	if AllSleeping(opts) {
		t.Fatal("treated unknown intent as a completed stop")
	}
	path := filepath.Join(stopped, "manifest.json")
	m, err := state.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	m.Stopped = true
	if err := state.WritePrivate(path, m); err != nil {
		t.Fatal(err)
	}
	inv, err = Collect(opts)
	if err != nil || !inv.Docker.Deferred || len(inv.Instances) != 2 {
		t.Fatal("polled Docker for a stopped peer", err)
	}
	for _, instance := range inv.Instances {
		if instance.Sleeping != (instance.Project == "sf-test") {
			t.Fatal("wrong sleep status", instance.Project)
		}
	}
	if _, err := os.Stat(os.Getenv("MARK")); !os.IsNotExist(err) {
		t.Fatal("queried Docker")
	}
	lock, err := state.AcquireLock(filepath.Join(stopped, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	locked := AllSleeping(opts)
	lock.Release()
	if locked {
		t.Fatal("ignored a locked instance")
	}
	release, err := lifecycle.HoldWork(stopped)
	if err != nil {
		t.Fatal(err)
	}
	deferred := AllSleeping(opts)
	release()
	if deferred || !AllSleeping(opts) {
		t.Fatal("one-off work did not suspend deferral")
	}
	if err := (state.Idle{Minutes: 30}).Save(dir); err != nil {
		t.Fatal(err)
	}
	if AllSleeping(opts) {
		t.Fatal("ignored wake")
	}
}

// A proxy reload can discover an external start without changing the
// peer's saved intent. The route calls for a Docker check, even if the
// peer has already stopped again by the time we collect.
func TestSleepingHostDirectPeer(t *testing.T) {
	installFakeDocker(t)
	base, legacy := t.TempDir(), t.TempDir()
	opts := Options{NewStateBase: base, LegacyStateBase: legacy}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root := gitRepo(t, "main")
	writeInstance(t, base, "sf-site", root, "main", []string{"web"}, nil)
	site := filepath.Join(base, "sf-site")
	state.SetWantRunning(site, true)
	check((state.Idle{Minutes: 1, Containers: []string{"abc"}}).Save(site))
	writeInstance(t, legacy, "idv-peer", gitRepo(t, "main"), "main", []string{"web"}, nil)
	path := filepath.Join(legacy, "idv-peer", "manifest.json")
	peer, err := state.ReadManifest(path)
	check(err)
	peer.Stopped = true
	host := filepath.Join(base, "proxy")
	check(os.MkdirAll(host, 0700))
	lock, err := state.AcquireLock(filepath.Join(host, "host.lock"))
	check(err)
	defer lock.Release()
	check(proxy.WritePort(base, 40123))
	check(state.WritePrivate(filepath.Join(host, "host-ready"), "current"))

	for _, tc := range []struct {
		name, hostname, selected, generation, idleProject string
		query, running                                    bool
	}{
		{"direct", "peer.localhost", "", "current", "", true, true},
		{"custom", "web.localhost", "web.localhost", "current", "", true, true},
		{"stale", "peer.localhost", "", "current", "", true, false},
		{"pending reload", "peer.localhost", "", "next", "", false, false},
		{"gateway", "peer.localhost", "", "current", "idv-peer", false, false},
		{"other app", "other.localhost", "", "current", "", false, false},
		{"sleeper", "sf-site.localhost", "", "current", "", false, false},
		{"dashboard", "stackfork.localhost", "stackfork.localhost", "current", "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer.Hostname = tc.selected
			check(state.WritePrivate(path, peer))
			route := proxy.Route{Hostname: tc.hostname, Target: "127.0.0.1:43123", IdleProject: tc.idleProject}
			check(state.WritePrivate(filepath.Join(host, "host.json"), map[string]any{
				"Port": 40123, "Generation": tc.generation, "Routes": []proxy.Route{route},
			}))
			t.Setenv("DOCKER_FAKE_PS", "")
			if tc.running {
				t.Setenv("DOCKER_FAKE_PS", psLine(t, "idv-peer", "web", "running", "", ""))
			}
			if AllSleeping(opts) == tc.query {
				t.Error("wrong deferral for watcher")
			}
			inv, err := Collect(opts)
			check(err)
			if inv.Docker.Deferred == tc.query || inv.Docker.Reachable != tc.query {
				t.Fatalf("wrong inventory deferral: %+v", inv.Docker)
			}
			for _, inst := range inv.Instances {
				if inst.Project == "idv-peer" {
					want := StateStopped
					if tc.running {
						want = StateRunning
					}
					if inst.State != want || inst.WantRunning || inst.WakeURL != "" {
						t.Fatalf("unexpected peer state %q, want running %t, wake URL %q", inst.State, inst.WantRunning, inst.WakeURL)
					}
					return
				}
			}
			t.Fatal("peer missing")
		})
	}
}

func TestWakeURLMatchesReload(t *testing.T) {
	installFakeDocker(t)
	base, legacy := t.TempDir(), t.TempDir()
	opts := Options{NewStateBase: base, LegacyStateBase: legacy}
	root := gitRepo(t, "main")
	project := "sf-site"
	writeInstance(t, base, project, root, "main", []string{"web"}, []state.PortAlloc{{Service: "web", Target: 8080, Host: 21111}}, map[string][]int{"web": {8080}})
	dir := filepath.Join(base, project)
	path := filepath.Join(dir, "manifest.json")
	m, err := state.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	m.WantRunning = true
	check := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	proxyDir := filepath.Join(base, "proxy")
	check(t, os.MkdirAll(proxyDir, 0700))
	hostPath := filepath.Join(proxyDir, "host.json")
	ackPath := filepath.Join(proxyDir, "host-ready")
	route := proxy.Route{Hostname: m.Hostname, Target: "127.0.0.1:51112", IdleProject: project}
	configure := func(port int, generation string, routes ...proxy.Route) {
		t.Helper()
		check(t, state.WritePrivate(hostPath, map[string]any{"Generation": generation, "Port": port, "Routes": routes}))
	}
	configure(proxy.DefaultPort, "first", route)
	check(t, state.WritePrivate(ackPath, "first"))
	lock := func(path string) func() {
		l, err := state.AcquireLock(path)
		check(t, err)
		return func() { check(t, l.Release()) }
	}
	defer lock(filepath.Join(proxyDir, "host.lock"))()
	check(t, state.WritePrivate(filepath.Join(base, "idle-port"), 51112))

	assert := func(t *testing.T, info state.Manifest, idle state.Idle, want bool) {
		t.Helper()
		check(t, state.WritePrivate(path, &info))
		check(t, idle.Save(dir))
		inv, err := Collect(opts)
		check(t, err)
		if len(inv.Instances) != 1 || !inv.Proxy.Running || inv.Instances[0].State != StateStopped {
			t.Fatal("expected a stopped stack and running proxy")
		}
		item := inv.Instances[0]
		if item.Sleeping != idle.Sleeping() || item.IdlePending != idle.Pending {
			t.Fatal("lost recovery state")
		}
		routes, err := lifecycle.GatherRoutes(base, legacy, "host")
		check(t, err)
		if want {
			if len(routes) != 1 || routes[0].IdleProject != project || routes[0].Target != "127.0.0.1:51112" || routes[0].Hostname != m.Hostname || item.WakeURL != knowledge.ProxyURL(m.Hostname, false, inv.Proxy.Port) {
				t.Fatalf("missing wake route or URL: %v %q", routes, item.WakeURL)
			}
		} else if len(routes) != 0 || item.WakeURL != "" {
			t.Fatalf("unavailable wake advertised: routes %v URL %q", routes, item.WakeURL)
		}
	}
	sleep := state.Idle{Minutes: 1, Containers: []string{"id"}}
	assert(t, *m, sleep, false)
	defer lock(filepath.Join(base, "watch.lock"))()
	// A replacement has won the election but has no listener. The old
	// numeric port and the matching host acknowledgement survived the crash.
	assert(t, *m, sleep, false)
	recovering := sleep
	recovering.Pending = true
	assert(t, *m, recovering, false)
	defer lock(filepath.Join(base, "idle-gateway.lock"))()
	assert(t, *m, sleep, true)
	t.Run("inventory crosses transition", func(t *testing.T) {
		bin := t.TempDir()
		testsupport.FakeExe(t, filepath.Join(bin, "docker"), `#!/bin/sh
set -eu
[ "$1" = ps ] || exit 1
echo ps >> "$CALLS"
if [ -f "$NEXT" ]; then
  printf '%s\n' "$OLD"
  mv "$NEXT" "$IDLE"
else
  printf '%s\n' "$NEW"
  if [ -f "$AGAIN" ]; then mv "$AGAIN" "$IDLE"; fi
fi
`)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		idlePath := filepath.Join(dir, "idle.json")
		t.Setenv("IDLE", idlePath)
		up := psRow(t, project, "web", "web-1", "running", "Up", false)
		down := psRow(t, project, "web", "web-1", "exited", "Exited (0)", false)
		awake := state.Idle{Minutes: 1}
		asleep := state.Idle{Minutes: 1, Containers: []string{"id-web-1"}}
		stopping, waking := asleep, asleep
		stopping.Pending, stopping.PendingTarget = true, "exited"
		waking.Pending, waking.PendingTarget = true, "running"
		for _, tc := range []struct {
			name           string
			before, after  state.Idle
			old, fresh     string
			wantState      string
			deferred, link bool
			calls          int
		}{
			{"stop confirmed", stopping, asleep, up, down, StateStopped, true, true, 1},
			{"whole stop", awake, asleep, up, down, StateStopped, true, true, 1},
			{"missing acknowledgement", stopping, asleep, up, down, StateStopped, true, false, 1},
			{"wake completed", waking, awake, down, up, StateRunning, false, false, 2},
			{"running during wake", waking, waking, up, down, StateRunning, false, true, 1},
			{"running during stop", stopping, stopping, up, down, StateRunning, false, true, 1},
			{"missing acknowledgement during wake", waking, waking, up, down, StateRunning, false, false, 1},
			{"unchanged pending", waking, waking, down, up, StateStopped, false, true, 1},
			{"unchanged awake", awake, awake, up, down, StateRunning, false, false, 1},
			{"unknown peer", stopping, asleep, up, up, StateRunning, false, false, 2},
			// A new stop begins during the retry. The gateway still owns recovery.
			{"second change", waking, awake, down, up, StateRunning, false, true, 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if strings.HasPrefix(tc.name, "missing acknowledgement") {
					check(t, os.Remove(ackPath))
					defer func() { check(t, state.WritePrivate(ackPath, "first")) }()
				}
				if tc.name == "unknown peer" {
					writeInstance(t, legacy, "idv-other", root, "main", []string{"db"}, nil)
					defer os.RemoveAll(filepath.Join(legacy, "idv-other"))
				}
				for _, key := range []string{"NEXT", "AGAIN", "CALLS"} {
					t.Setenv(key, filepath.Join(t.TempDir(), key))
				}
				t.Setenv("OLD", tc.old)
				t.Setenv("NEW", tc.fresh)
				if tc.name == "second change" {
					check(t, stopping.Save(dir))
					check(t, os.Rename(idlePath, os.Getenv("AGAIN")))
				}
				check(t, tc.after.Save(dir))
				check(t, os.Rename(idlePath, os.Getenv("NEXT")))
				check(t, tc.before.Save(dir))
				inv, err := Collect(opts)
				check(t, err)
				calls, err := os.ReadFile(os.Getenv("CALLS"))
				check(t, err)
				if strings.Count(string(calls), "ps") != tc.calls || inv.Docker.Deferred != tc.deferred || inv.Docker.Reachable == tc.deferred {
					t.Errorf("unexpected Docker reads %q, status %+v", calls, inv.Docker)
				}
				for _, item := range inv.Instances {
					if item.Project != project {
						continue
					}
					wantURL := ""
					if tc.link {
						wantURL = knowledge.ProxyURL(m.Hostname, false, proxy.DefaultPort)
					}
					if item.State != tc.wantState || item.WakeURL != wantURL || item.Sleeping != tc.after.Sleeping() || item.IdlePending != (tc.after.Pending || tc.name == "second change") {
						t.Errorf("state %s, link %q, sleeping %t, pending %t", item.State, item.WakeURL, item.Sleeping, item.IdlePending)
					}
					return
				}
				t.Fatal("missing project")
			})
		}
		check(t, sleep.Save(dir))
	})
	t.Run("watcher replacement", func(t *testing.T) {
		// The dashboard publishes its new port before the host proxy
		// reads the new route table. Neither file alone means ready.
		check(t, state.WritePrivate(filepath.Join(base, "idle-port"), 51113))
		updated := route
		updated.Target = "127.0.0.1:51113"
		unavailable := func(stage string) {
			t.Helper()
			inv, err := Collect(opts)
			check(t, err)
			if !inv.Docker.Deferred || len(inv.Instances) != 1 || !inv.Instances[0].Sleeping || inv.Instances[0].WakeURL != "" {
				t.Errorf("expected a sleeper without a wake URL at %s", stage)
			}
		}
		unavailable("old gateway")
		configure(proxy.DefaultPort, "next", updated)
		unavailable("old acknowledgement")
		check(t, os.Remove(ackPath))
		unavailable("missing acknowledgement")
		check(t, state.WritePrivate(ackPath, "error-next"))
		unavailable("failed reload")
		check(t, state.WritePrivate(ackPath, "next"))
		configure(proxy.DefaultPort+1, "next", updated)
		unavailable("other listener")
		configure(proxy.DefaultPort, "next")
		unavailable("missing route")
		configure(proxy.DefaultPort, "next", updated, updated)
		unavailable("duplicate route")
		wrong := updated
		wrong.IdleProject = "sf-other"
		configure(proxy.DefaultPort, "next", wrong)
		unavailable("other project")
		wrong = updated
		wrong.Hostname = "other.localhost"
		configure(proxy.DefaultPort, "next", wrong)
		unavailable("other hostname")
		configure(proxy.DefaultPort, "next", updated)
		inv, err := Collect(opts)
		check(t, err)
		if !inv.Docker.Deferred || len(inv.Instances) != 1 || inv.Instances[0].WakeURL != knowledge.ProxyURL(m.Hostname, false, inv.Proxy.Port) {
			t.Fatal("acknowledged replacement unavailable")
		}
	})
	check(t, state.WritePrivate(filepath.Join(base, "idle-port"), 51112))
	t.Run("Caddy", func(t *testing.T) {
		check(t, os.Remove(hostPath))
		t.Setenv("DOCKER_FAKE_PROXY_RUNNING", "true")
		assert(t, *m, sleep, true)
	})
	configure(proxy.DefaultPort, "final", route)
	check(t, state.WritePrivate(ackPath, "final"))
	pending := sleep
	pending.Pending = true
	assert(t, *m, pending, true)
	t.Run("malformed confirmation", func(t *testing.T) {
		// A type error may leave the minutes and IDs in the decoded value.
		check(t, state.WritePrivate(filepath.Join(dir, "idle.json"), map[string]any{
			"minutes": 1, "containers": []string{"id"}, "confirmed": "true",
		}))
		if _, err := state.ReadIdle(dir); err == nil {
			t.Fatal("invalid idle record accepted")
		}
		inv, err := Collect(opts)
		check(t, err)
		routes, err := lifecycle.GatherRoutes(base, legacy, "host")
		check(t, err)
		if len(inv.Instances) != 1 || inv.Docker.Deferred || !inv.Docker.Reachable || inv.Instances[0].WakeURL != "" || len(routes) != 0 {
			t.Fatal("partial idle record used for wake", routes)
		}

		// A damaged policy cannot authorize wake, but Compose can
		// independently confirm the normal route of a running service.
		bin := t.TempDir()
		const running = `{"ID":"a","Name":"web-1","Service":"web","State":"running","Publishers":[{"Protocol":"tcp","PublishedPort":21111,"TargetPort":8080}]}`
		testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\nprintf '%s' '"+running+"'\n")
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		routes, err = lifecycle.GatherRoutes(base, legacy, "host")
		check(t, err)
		if len(routes) != 1 || routes[0].IdleProject != "" || routes[0].Target != "127.0.0.1:21111" {
			t.Fatal("lost ordinary running route", routes)
		}
	})
	disabled := sleep
	disabled.Minutes = 0
	t.Run("disabled", func(t *testing.T) { assert(t, *m, disabled, false) })
	for name, change := range map[string]func(*state.Manifest){
		"manual stop":        func(m *state.Manifest) { m.WantRunning = false; m.Stopped = true },
		"no intent":          func(m *state.Manifest) { m.WantRunning = false },
		"conflicting intent": func(m *state.Manifest) { m.Stopped = true },
		"other project":      func(m *state.Manifest) { m.Project = "sf-other" },
		"invalid hostname":   func(m *state.Manifest) { m.Hostname = "invalid" },
		"dashboard":          func(m *state.Manifest) { m.Hostname = "stackfork.localhost" },
		"host route":         func(m *state.Manifest) { m.Routes = map[string]int{"web": 21111} },
	} {
		t.Run(name, func(t *testing.T) {
			info := *m
			change(&info)
			assert(t, info, sleep, false)
			assert(t, info, pending, false)
		})
	}
	t.Run("partial recovery", func(t *testing.T) {
		writeInstance(t, base, project, root, "main", []string{"web", "db"}, m.Ports, map[string][]int{"web": {8080}})
		check(t, state.WritePrivate(path, m))
		t.Setenv("DOCKER_FAKE_PS", psLine(t, project, "web", "exited", "Exited (0)", "")+"\n"+
			psLine(t, project, "db", "running", "Up", "")+"\n")
		waiting := state.Idle{Minutes: 1, Pending: true, Containers: []string{"app-id", "db-id"}}
		verify := func(p state.Idle, want string) {
			t.Helper()
			check(t, p.Save(dir))
			inv, err := Collect(opts)
			check(t, err)
			if len(inv.Instances) != 1 || !inv.Docker.Reachable || inv.Docker.Deferred {
				t.Fatal("partial recovery needs a live inventory")
			}
			item := inv.Instances[0]
			if item.State != StatePartial || item.IdlePending != p.Pending || item.Sleeping || item.WakeURL != want {
				t.Fatalf("partial recovery: state %q pending %t sleeping %t URL %q, want %q", item.State, item.IdlePending, item.Sleeping, item.WakeURL, want)
			}
		}
		verify(state.Idle{Minutes: 1}, "")
		configure(proxy.DefaultPort, "partial", route)
		verify(waiting, "") // No acknowledgement for the new generation yet.
		check(t, state.WritePrivate(ackPath, "partial"))
		for _, target := range []string{"running", "exited", ""} {
			waiting.PendingTarget = target
			verify(waiting, knowledge.ProxyURL(m.Hostname, false, proxy.DefaultPort))
		}
		stopped := *m
		stopped.Stopped = true
		check(t, state.WritePrivate(path, &stopped))
		verify(waiting, "")
	})
	t.Run("entry target", func(t *testing.T) {
		configure(proxy.DefaultPort, "target", route)
		check(t, state.WritePrivate(ackPath, "target"))
		info := *m
		info.Ports = append([]state.PortAlloc{{Service: "web", Target: 80, Host: 21112}, {Service: "web", Target: 443, Host: 21113}}, m.Ports...)
		writeInstance(t, base, project, root, "main", []string{"web", "db"}, info.Ports, map[string][]int{"web": {80, 8080, 443, 8081}})
		check(t, state.WritePrivate(path, &info))
		t.Setenv("DOCKER_FAKE_PS", psLine(t, project, "web", "exited", "Exited (0)", "")+"\n"+psLine(t, project, "db", "running", "Up", "")+"\n")
		file := filepath.Join(root, ".stackfork", "knowledge.json")
		for _, tc := range []struct {
			name  string
			entry *knowledge.Entry
			wake  bool
		}{
			{"none", &knowledge.Entry{None: true}, false},
			{"unknown service", &knowledge.Entry{Service: "old", Port: 8080}, false},
			{"missing mapping", &knowledge.Entry{Service: "web", Port: 8081}, false},
			{"https", &knowledge.Entry{Service: "web", Port: 443}, false},
			{"unreadable", nil, false},
			{"no file", nil, true},
			{"no entry", nil, true},
			{"restored", &knowledge.Entry{Service: "web", Port: 8080}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				switch tc.name {
				case "unreadable":
					check(t, os.MkdirAll(filepath.Dir(file), 0700))
					check(t, os.WriteFile(file, []byte("{"), 0600))
				case "no file":
					if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
						t.Fatal(err)
					}
				default:
					check(t, (&knowledge.Knowledge{Entry: tc.entry}).Save(file))
				}
				for _, pending := range []bool{false, true} {
					p := state.Idle{Minutes: 1, Pending: pending, Containers: []string{"app-id", "db-id"}}
					check(t, p.Save(dir))
					inv, err := Collect(opts)
					check(t, err)
					if len(inv.Instances) != 1 || inv.Docker.Deferred == pending {
						t.Fatal("unexpected poll or missing branch")
					}
					item := inv.Instances[0]
					want := ""
					if tc.wake {
						want = knowledge.ProxyURL(m.Hostname, false, proxy.DefaultPort)
					}
					if pending && item.State != StatePartial || !pending && item.State != StateStopped {
						t.Fatal("unexpected recovery state", item.State)
					}
					if item.IdlePending != pending || item.Sleeping == pending || item.WakeURL != want {
						t.Errorf("pending %v got wake %q, want %q", pending, item.WakeURL, want)
					}
				}
			})
		}
	})
	t.Run("entry path", func(t *testing.T) {
		// The host has acknowledged the route. A GET to the recorded
		// path must also be capable of waking the branch.
		configure(proxy.DefaultPort, "entry", route)
		check(t, state.WritePrivate(ackPath, "entry"))
		writeInstance(t, base, project, root, "main", []string{"web", "db"}, m.Ports, map[string][]int{"web": {8080}})
		check(t, state.WritePrivate(path, m))
		t.Setenv("DOCKER_FAKE_PS", psLine(t, project, "web", "exited", "Exited (0)", "")+"\n"+psLine(t, project, "db", "running", "Up", "")+"\n")
		for _, entry := range []struct {
			path string
			wake bool
		}{
			{"/metrics", false}, {"/HEALTH/?check=1#top", false}, {"/%72eadyz", false},
			{"/./healthz", false}, {"/favicon.ico", false},
			{"/app?next=/health#top", true}, {"/health/check", true},
		} {
			k := &knowledge.Knowledge{Entry: &knowledge.Entry{Service: "web", Port: 8080, Path: entry.path}}
			check(t, k.Save(filepath.Join(root, ".stackfork", "knowledge.json")))
			for _, partial := range []bool{false, true} {
				p := state.Idle{Minutes: 1, Pending: partial, Containers: []string{"app-id", "db-id"}}
				check(t, p.Save(dir))
				inv, err := Collect(opts)
				check(t, err)
				if len(inv.Instances) != 1 || inv.Docker.Deferred == partial {
					t.Fatal("unexpected Docker poll", partial)
				}
				item := inv.Instances[0]
				if partial && (item.State != StatePartial || !item.IdlePending) || !partial && (item.State != StateStopped || !item.Sleeping) {
					t.Fatal("lost recovery state", partial, item.State)
				}
				want := ""
				if entry.wake {
					want = knowledge.ProxyURL(m.Hostname, false, proxy.DefaultPort) + entry.path
				}
				if item.WakeURL != want {
					t.Errorf("%s entry %q: wake URL %q, want %q", item.State, entry.path, item.WakeURL, want)
				}
			}
		}
	})
}

func TestResourceContainerIDs(t *testing.T) {
	services := []Service{{Name: "web"}, {Name: "db"}, {Name: "host:web", Host: &HostInfo{PID: 42}}}
	fillContainerIDs(services, []containerRow{
		{Service: "web", State: "running", ID: "replica-b"},
		{Service: "web", State: "running", ID: "one-off", OneOff: true},
		{Service: "web", State: "exited", ID: "old"},
		{Service: "web", State: "running", ID: "replica-a"},
		{Service: "db", State: "running", ID: "database-id"},
	})
	if got := strings.Join(services[0].ContainerIDs, ","); got != "replica-a,replica-b" {
		t.Fatalf("web replicas = %q", got)
	}
	if got := strings.Join(services[1].ContainerIDs, ","); got != "database-id" || len(services[2].ContainerIDs) != 0 {
		t.Fatalf("unexpected IDs: %+v", services)
	}
	b, err := json.Marshal(services)
	if err != nil || strings.Contains(string(b), "replica-a") || strings.Contains(string(b), "database-id") {
		t.Fatalf("internal IDs in inventory: %s, %v", b, err)
	}
}
