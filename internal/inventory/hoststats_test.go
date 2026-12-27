package inventory

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/state"
)

func TestParseAndSumProcessTree(t *testing.T) {
	rows := parsePS(`  1     0   1000  0.0
 10     1   2048  1.5
 11    10   4096  2.0
 12    11   1024  0.5
 20     1   9999 50.0
garbage line
`)
	if len(rows) != 5 {
		t.Fatalf("rows: %+v", rows)
	}
	rss, cpu, ok := treeUsage(rows, 10)
	if !ok || rss != (2048+4096+1024)*1024 || cpu < 3.99 || cpu > 4.01 {
		t.Errorf("tree of 10: rss=%d cpu=%v ok=%v", rss, cpu, ok)
	}
	if _, _, ok := treeUsage(rows, 777); ok {
		t.Errorf("a pid ps did not list must report not found")
	}
}

// hostInstance writes an instance with one running compose service db and
// the given host procs, and returns its dir.
func hostInstance(t *testing.T, procs map[string]state.HostProc) (base, dir string) {
	t.Helper()
	installFakeDocker(t)
	base = t.TempDir()
	root := gitRepo(t, "main")
	writeInstance(t, base, "sf-hoststat-1", root, "main", []string{"db"}, nil)
	dir = filepath.Join(base, "sf-hoststat-1")
	m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	m.HostProcs = procs
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DOCKER_FAKE_PS", psLine(t, "sf-hoststat-1", "db", "running", "Up 5 minutes", "")+"\n")
	return base, dir
}

func TestHostServiceShowsPidResourcesAndOneJobPerPoll(t *testing.T) {
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	port := startListener(t)
	base, dir := hostInstance(t, map[string]state.HostProc{
		"app": {PID: os.Getpid(), StartedAt: start, Cmdline: os.Args, Port: port},
		"api": {PID: 999999, StartedAt: "1970-01-01T00:00:00Z", Cmdline: []string{"x"}, Port: 40999},
	})
	began := time.Now().Add(-12 * time.Minute).UTC().Format(time.RFC3339)
	if err := state.WriteHostRecord(dir, state.HostRecord{Name: "app", PID: os.Getpid(), SupervisorPID: os.Getpid(), StartedAt: began, Port: port}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	old := runPS
	runPS = func() (string, error) {
		calls++
		return " " + strconv.Itoa(os.Getpid()) + " 1 319488 3.0\n", nil
	}
	t.Cleanup(func() { runPS = old })

	inst := collectOne(t, base)
	if calls != 1 {
		t.Errorf("ps calls per poll = %d, want 1", calls)
	}
	var app, api Service
	for _, s := range inst.Services {
		switch s.Name {
		case "host:app":
			app = s
		case "host:api":
			api = s
		}
	}
	h := app.Host
	if h == nil || !h.Listening || h.PID != os.Getpid() || h.RSSBytes != 319488*1024 || h.CPUPercent != 3 || h.StartedAt != began || !h.Measured {
		t.Fatalf("app host: %+v", h)
	}
	if app.State != "running" || !strings.Contains(app.Meta, "312 MB") || !strings.Contains(app.Meta, "3% CPU") || !strings.Contains(app.Meta, "up 12m") || !strings.Contains(app.Meta, "pid ") {
		t.Errorf("app meta %q state %s", app.Meta, app.State)
	}
	// a row that has the memory and the CPU in columns does not say them again
	if life := "pid " + strconv.Itoa(os.Getpid()) + " · up 12m"; app.Life() != life || !app.Host.Measured || api.Life() != api.Meta || (Service{Meta: "x"}).Life() != "x" {
		t.Errorf("%q, want %q; %q", app.Life(), life, api.Life())
	}
	if api.State != "exited" || api.Host == nil || api.Host.Listening {
		t.Errorf("api: %+v", api)
	}
	if inst.State != StateRunning {
		t.Errorf("an app that left no record is not known to be a server, got %s", inst.State)
	}
}

func TestExitedHostAppMakesInstancePartialWithWarning(t *testing.T) {
	base, dir := hostInstance(t, map[string]state.HostProc{
		"api": {PID: 999999, StartedAt: "1970-01-01T00:00:00Z", Cmdline: []string{"x"}, Port: 40999},
	})
	code := 1
	exited := time.Date(2026, 10, 23, 17, 12, 0, 0, time.Local)
	if err := state.WriteHostRecord(dir, state.HostRecord{Name: "api", PID: 999999, SupervisorPID: 999999, StartedAt: "1970-01-01T00:00:00Z",
		ExitedAt: exited.UTC().Format(time.RFC3339), ExitCode: &code, Listened: true}); err != nil {
		t.Fatal(err)
	}
	inst := collectOne(t, base)
	if inst.State != StatePartial {
		t.Fatalf("state %s", inst.State)
	}
	want := "host app api is not running (exited 1 at 17:12); start it with `stackfork host restart api` or Restart in the dashboard"
	found := false
	for _, w := range inst.Warnings {
		found = found || w == want
	}
	if !found {
		t.Errorf("warnings %q lack %q", inst.Warnings, want)
	}
	var api Service
	for _, s := range inst.Services {
		if s.Name == "host:api" {
			api = s
		}
	}
	if api.Meta != "exited 1 at 17:12" || api.Host.ExitCode == nil || *api.Host.ExitCode != 1 {
		t.Errorf("api: meta=%q host=%+v", api.Meta, api.Host)
	}
}

func TestRecycledPidIsNotRunning(t *testing.T) {
	// this very process is alive, but the recorded start time is not its own
	base, _ := hostInstance(t, map[string]state.HostProc{
		"app": {PID: os.Getpid(), StartedAt: "1970-01-01T00:00:00Z", Cmdline: os.Args, Port: startListener(t)},
	})
	inst := collectOne(t, base)
	for _, s := range inst.Services {
		if s.Name == "host:app" && s.State == "running" {
			t.Errorf("a pid with another start time must not count as running: %+v", s)
		}
	}
}

func TestComposeRunningIgnoresHostApps(t *testing.T) {
	host := Service{Name: "host:app", Kind: "host", State: "exited"}
	if !(Instance{State: StatePartial, Services: []Service{{Name: "db", State: "running"}, host}}).ComposeRunning() {
		t.Error("a down host app alone must not count against the containers")
	}
	if (Instance{State: StatePartial, Services: []Service{{Name: "db", State: "exited"}, host}}).ComposeRunning() {
		t.Error("a stopped container is not running")
	}
	if (Instance{State: StateStopped}).ComposeRunning() {
		t.Error("stopped")
	}
}

func TestAliveHostAppThatDoesNotListenYetIsStarting(t *testing.T) {
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close() // a port nothing listens on
	base, dir := hostInstance(t, map[string]state.HostProc{
		"app": {PID: os.Getpid(), StartedAt: start, Cmdline: os.Args, Port: port},
	})
	state.WriteHostRecord(dir, state.HostRecord{Name: "app", PID: os.Getpid(), SupervisorPID: os.Getpid(), StartedAt: time.Now().UTC().Format(time.RFC3339), Port: port}) //nolint:errcheck // test
	inst := collectOne(t, base)
	for _, s := range inst.Services {
		if s.Name == "host:app" {
			if s.State != "starting" || s.Host == nil || s.Host.Listening || len(s.Endpoints) != 0 {
				t.Errorf("alive but not listening: %+v", s)
			}
		}
	}
	if inst.State != StateRunning {
		t.Errorf("a starting host app is not a reason for partial, got %s", inst.State)
	}
}

// A dev server may listen on all interfaces or on IPv6 only (Vite does either);
// a supervisor that is alive and a port that answers is running.
func TestHostAppListeningOnAnyInterfaceIsRunning(t *testing.T) {
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	for _, addr := range []string{"0.0.0.0:0", "[::]:0", "[::1]:0", "127.0.0.1:0"} {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			continue // no IPv6 here
		}
		port := ln.Addr().(*net.TCPAddr).Port
		base, _ := hostInstance(t, map[string]state.HostProc{
			"app": {PID: os.Getpid(), StartedAt: start, Cmdline: os.Args, Port: port},
		})
		inst := collectOne(t, base)
		ln.Close()
		for _, s := range inst.Services {
			if s.Name == "host:app" && (s.State != "running" || s.Host == nil || !s.Host.Listening) {
				t.Errorf("listening on %s: %+v", addr, s)
			}
		}
	}
}

// A record written by another supervisor (another pid) says nothing about this entry.
func TestHostRecordOfAnotherSupervisorIsUnknown(t *testing.T) {
	base, dir := hostInstance(t, map[string]state.HostProc{
		"api": {PID: 999999, StartedAt: "1970-01-01T00:00:00Z", Cmdline: []string{"x"}, Port: 40999},
	})
	code := 1
	if err := state.WriteHostRecord(dir, state.HostRecord{Name: "api", SupervisorPID: 12345, ExitedAt: "2026-10-23T17:12:00Z", ExitCode: &code}); err != nil {
		t.Fatal(err)
	}
	for _, s := range collectOne(t, base).Services {
		if s.Name == "host:api" && (s.Meta != "exited (details unknown)" || s.Host.ExitCode != nil) {
			t.Errorf("api: meta=%q host=%+v", s.Meta, s.Host)
		}
	}
}

// What another supervisor wrote does not say either when this app started.
func TestAnAppStartedWhenItsOwnSupervisorSays(t *testing.T) {
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	base, dir := hostInstance(t, map[string]state.HostProc{"app": {PID: os.Getpid(), StartedAt: start, Cmdline: os.Args}})
	for pid, want := range map[int]string{12345: start, os.Getpid(): "2020-06-01T10:00:00Z"} {
		if err := state.WriteHostRecord(dir, state.HostRecord{Name: "app", SupervisorPID: pid, StartedAt: "2020-06-01T10:00:00Z"}); err != nil {
			t.Fatal(err)
		}
		for _, s := range collectOne(t, base).Services {
			if s.Host != nil && s.Host.StartedAt != want {
				t.Errorf("supervisor %d: %s, want %s", pid, s.Host.StartedAt, want)
			}
		}
	}
}

// A branch that is gone has no services, and an app of it can still run.
func TestTheAppsOfABranchThatIsGone(t *testing.T) {
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	base, dir := hostInstance(t, map[string]state.HostProc{"app": {PID: os.Getpid(), StartedAt: start, Cmdline: os.Args}})
	if got := collectOne(t, base); len(got.Stray) != 0 || len(got.Services) != 2 {
		t.Fatalf("it is there: %+v %+v", got.Stray, got.Services)
	}
	path := filepath.Join(dir, "manifest.json")
	m, err := state.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	root := m.Root
	for want, change := range map[string]func(){
		StateMissingBranch:   func() { m.Root, m.Branch = root, "gone" },
		StateMissingCheckout: func() { m.Root, m.Branch = filepath.Join(root, "gone"), "main" },
	} {
		change()
		if err := state.WritePrivate(path, m); err != nil {
			t.Fatal(err)
		}
		got := collectOne(t, base)
		if got.State != want || len(got.Services) != 0 || len(got.Stray) != 1 || got.Stray[0].State != "running" || got.Stray[0].Host.PID != os.Getpid() {
			t.Errorf("%s: %s %+v %+v", want, got.State, got.Services, got.Stray)
		}
		if b, err := json.Marshal(got); err != nil || strings.Contains(string(b), "host:app") {
			t.Errorf("%s: nobody else hears of it: %s %v", want, b, err)
		}
	}
}

// A pid that lives past the grace period while its port does not answer is
// "running" with Listening false: the chip says it is not answering.
func TestAliveHostAppNotAnsweringAfterGraceIsRunningNotListening(t *testing.T) {
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	base, dir := hostInstance(t, map[string]state.HostProc{
		"app": {PID: os.Getpid(), StartedAt: start, Cmdline: os.Args, Port: port},
	})
	began := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	state.WriteHostRecord(dir, state.HostRecord{Name: "app", PID: os.Getpid(), SupervisorPID: os.Getpid(), StartedAt: began, Port: port}) //nolint:errcheck // test
	inst := collectOne(t, base)
	for _, s := range inst.Services {
		if s.Name == "host:app" && (s.State != "running" || s.Host == nil || s.Host.Listening || s.Host.Port != port) {
			t.Errorf("alive, not answering, past the grace period: %+v", s)
		}
	}
}

func finishedInstance(t *testing.T, code int, listened, cascade bool) Instance {
	t.Helper()
	base, dir := hostInstance(t, map[string]state.HostProc{
		"review-checks": {PID: 999999, StartedAt: "1970-01-01T00:00:00Z", Cmdline: []string{"x"}, Port: 40999},
	})
	exited := time.Date(2026, 10, 23, 18, 10, 0, 0, time.Local)
	if err := state.WriteHostRecord(dir, state.HostRecord{Name: "review-checks", PID: 999999, SupervisorPID: 999999, StartedAt: "1970-01-01T00:00:00Z",
		ExitedAt: exited.UTC().Format(time.RFC3339), ExitCode: &code, Listened: listened, StoppedByCascade: cascade}); err != nil {
		t.Fatal(err)
	}
	return collectOne(t, base)
}

func TestOneoffHostAppThatExitedZeroIsFinishedWithoutWarning(t *testing.T) {
	inst := finishedInstance(t, 0, false, false)
	for _, s := range inst.Services {
		if s.Name == "host:review-checks" && (s.State != "finished" || s.Meta != "exit 0 at 18:10") {
			t.Errorf("one-shot: state=%s meta=%q", s.State, s.Meta)
		}
	}
	if inst.State != StateRunning || len(inst.Warnings) != 0 {
		t.Errorf("a finished one-shot is no attention: state=%s warnings=%q", inst.State, inst.Warnings)
	}
}

// A server that ended is missing, whatever its exit code. A command that
// failed is not: its row says how it ended.
func TestOnlyAServerThatEndedIsMissing(t *testing.T) {
	for _, c := range []struct {
		code     int
		listened bool
		state    string
		warnings int
	}{{0, true, StatePartial, 1}, {2, true, StatePartial, 1}, {2, false, StateRunning, 0}} {
		inst := finishedInstance(t, c.code, c.listened, false)
		if inst.State != c.state || len(inst.Warnings) != c.warnings {
			t.Errorf("code %d listened %v: state=%s warnings=%q", c.code, c.listened, inst.State, inst.Warnings)
		}
	}
}

// A worker that stopped with something that it needs has not finished, and it is no
// problem of its own. A server that ended by itself is one.
func TestAnAppThatAStopTookAlong(t *testing.T) {
	host := func(services []Service) (out []Service) {
		for _, s := range services {
			if s.Host != nil {
				out = append(out, s)
			}
		}
		return out
	}
	for _, listened := range []bool{false, true} {
		apps := host(finishedInstance(t, 0, listened, true).Services)
		if len(apps) != 1 || apps[0].State != "exited" || !apps[0].Host.StoppedByCascade {
			t.Fatalf("%+v", apps)
		}
		if got := AppProblems(apps); len(got) != 0 {
			t.Errorf("listened %v: %v", listened, got)
		}
	}
	if got := AppProblems(host(finishedInstance(t, 0, true, false).Services)); !got["review-checks"] || len(got) != 1 {
		t.Errorf("%v", got)
	}
}

// Docker lost the containers while a host app kept running: partial, with a
// warning that says what Start and Stop do.
func TestStoppedContainersWithALiveHostAppArePartial(t *testing.T) {
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	port := startListener(t)
	base, _ := hostInstance(t, map[string]state.HostProc{
		"api": {PID: os.Getpid(), StartedAt: start, Cmdline: os.Args, Port: port},
	})
	t.Setenv("DOCKER_FAKE_PS", "")
	inst := collectOne(t, base)
	if inst.State != StatePartial {
		t.Fatalf("state %s", inst.State)
	}
	found := false
	for _, w := range inst.Warnings {
		found = found || strings.Contains(w, "containers are stopped but host apps api still run")
	}
	if !found {
		t.Errorf("warnings %q", inst.Warnings)
	}
}

// A migrate job that finished (exited 0) does not make the stack partial, so
// a host app can still read the instance's env; a server that exited 0 does.
func TestFinishedJobDoesNotMakeStackPartial(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	root := gitRepo(t, "main")
	writeInstance(t, base, "sf-job-1", root, "main", []string{"db", "migrate"}, nil)
	t.Setenv("DOCKER_FAKE_PS", psLine(t, "sf-job-1", "db", "running", "Up 5 minutes", "")+"\n"+
		psLine(t, "sf-job-1", "migrate", "exited", "Exited (0) 5 minutes ago", "")+"\n")
	inv, err := Collect(Options{NewStateBase: base, LegacyStateBase: t.TempDir(), Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if got := inv.Instances[0]; got.State != StateRunning || !got.ComposeRunning() || len(got.Warnings) != 0 {
		t.Errorf("state %q, warnings %v, services %+v", got.State, got.Warnings, got.Services)
	}
	t.Setenv("DOCKER_FAKE_PS", psLine(t, "sf-job-1", "db", "running", "Up 5 minutes", "")+"\n"+
		psLine(t, "sf-job-1", "migrate", "exited", "Exited (1) 5 minutes ago", "")+"\n")
	inv, _ = Collect(Options{NewStateBase: base, LegacyStateBase: t.TempDir(), Version: "test"})
	if got := inv.Instances[0]; got.State != StatePartial || got.ComposeRunning() {
		t.Errorf("a failed job must stay partial: %q", got.State)
	}
}
