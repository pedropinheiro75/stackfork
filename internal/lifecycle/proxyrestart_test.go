package lifecycle

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

func TestProxyTargetsPicksRunningAppsWithProxyURLs(t *testing.T) {
	plan := knowledge.Plan{Steps: []knowledge.Step{
		{ID: "api", Kind: knowledge.KindHost, Name: "api", Cmd: "env UI_URL={{app.url}} node api"},
		{ID: "app", Kind: knowledge.KindHost, Name: "app", Cmd: "env API={{api.url}} vite --port {{port}}"},
		{ID: "wk", Kind: knowledge.KindHost, Name: "worker", Cmd: "node worker {{app.url}}"},
	}}
	k := &knowledge.Knowledge{Plan: plan}
	m := &state.Manifest{HostProcs: map[string]state.HostProc{"api": {PID: 1}, "app": {PID: 2}, "worker": {PID: 3}}}
	names := func(running func(state.HostProc) bool) []string {
		var out []string
		for _, t := range proxyTargets(m, k, plan, knowledge.ModeHybrid, running) {
			out = append(out, t.Name)
		}
		return out
	}
	// app is the served app: api and worker use its URL, app only uses api's.
	if got := names(func(state.HostProc) bool { return true }); !reflect.DeepEqual(got, []string{"api", "worker"}) {
		t.Fatalf("got %v", got)
	}
	// a stopped app is left alone
	if got := names(func(p state.HostProc) bool { return p.PID != 1 }); !reflect.DeepEqual(got, []string{"worker"}) {
		t.Fatalf("got %v", got)
	}
}

// The page says which local apps a stop of the proxy restarts: the ones that run, use an
// address of the proxy and have a plan that is trusted here.
func TestProxyApps(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	newBase := t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	k := &knowledge.Knowledge{Schema: knowledge.CurrentSchema, Status: knowledge.StatusVerified, Plan: knowledge.Plan{Status: knowledge.PlanRecorded, Steps: []knowledge.Step{
		{ID: "app", Kind: knowledge.KindHost, Name: "app", Cmd: "vite --origin {{url}}"}, {ID: "job", Kind: knowledge.KindHost, Name: "job", Cmd: "node job"}, {ID: "off", Kind: knowledge.KindHost, Name: "off", Cmd: "node {{app.url}}"}}}}
	if err := k.Save(filepath.Join(root, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	alive := state.HostProc{PID: os.Getpid(), StartedAt: start, Cmdline: os.Args}
	mine := alive // a person started it, with an address of the proxy: it has no plan to trust
	mine.Restart = []string{"--", "node", "worker", "{{app.url}}"}
	for _, m := range []*state.Manifest{
		{Project: "sf-a-0123456789ab", Root: root, Branch: "main", HostProcs: map[string]state.HostProc{"app": alive, "job": alive, "mine": mine, "off": {PID: 999999}}},
		{Project: "sf-gone-0123456789ab", Root: filepath.Join(root, "gone"), Branch: "x", HostProcs: map[string]state.HostProc{"app": alive}},
	} {
		if err := os.MkdirAll(filepath.Join(newBase, m.Project), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := state.WritePrivate(filepath.Join(newBase, m.Project, "manifest.json"), m); err != nil {
			t.Fatal(err)
		}
	}
	if got := ProxyApps(newBase, t.TempDir()); !reflect.DeepEqual(got, map[string][]string{"sf-a-0123456789ab": {"mine"}}) {
		t.Errorf("nothing of a plan that nobody trusts here: %v", got)
	}
	if _, err := TrustHere(newBase, root, k.Plan); err != nil {
		t.Fatal(err)
	}
	if got := ProxyApps(newBase, t.TempDir()); !reflect.DeepEqual(got, map[string][]string{"sf-a-0123456789ab": {"app", "mine"}}) {
		t.Errorf("%v", got)
	}

	// a run in progress keeps its apps as they are
	rec, err := runs.Begin(filepath.Join(newBase, "sf-a-0123456789ab"), runs.Meta{Command: "start-env"})
	if err != nil {
		t.Fatal(err)
	}
	if got := ProxyApps(newBase, t.TempDir()); len(got) != 0 {
		t.Errorf("a run is in progress: %v", got)
	}
	rec.Finish(nil)

	// a legacy instance, whose only app has its own address
	mine.Restart = []string{"--", "vite", "--origin", "{{url}}"}
	legacyBase, other := t.TempDir(), filepath.Join(root, "other")
	if out, err := exec.Command("git", "init", "-q", other).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := os.MkdirAll(filepath.Join(legacyBase, "idv-old-0123456789ab"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := state.WritePrivate(filepath.Join(legacyBase, "idv-old-0123456789ab", "manifest.json"), &state.Manifest{Project: "idv-old-0123456789ab", Root: other, Branch: "main", HostProcs: map[string]state.HostProc{"app": mine}}); err != nil {
		t.Fatal(err)
	}
	if got := ProxyApps(t.TempDir(), legacyBase); !reflect.DeepEqual(got, map[string][]string{"idv-old-0123456789ab": {"app"}}) {
		t.Errorf("%v", got)
	}
}

// The error of a restart says whose app it was. This app is of somebody else: it shares
// the process group of the test, so nothing sends it a signal.
func TestAFailedRestartForTheProxyNamesTheInstance(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no process groups")
	}
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	newBase, root := t.TempDir(), t.TempDir()
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { child.Process.Kill(); child.Wait() }) //nolint:errcheck // it is ours
	start, err := state.ProcStart(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	const project = "sf-a-0123456789ab"
	if err := os.MkdirAll(filepath.Join(newBase, project), 0o700); err != nil {
		t.Fatal(err)
	}
	proc := state.HostProc{PID: child.Process.Pid, StartedAt: start, Cmdline: child.Args, Restart: []string{"--", "vite", "--origin", "{{url}}"}}
	if err := state.WritePrivate(filepath.Join(newBase, project, "manifest.json"), &state.Manifest{Project: project, Root: root, Branch: "main", HostProcs: map[string]state.HostProc{"web": proc}}); err != nil {
		t.Fatal(err)
	}
	err = RestartHostAppsForProxy(io.Discard, "proxy down", newBase, t.TempDir(), nil)
	if err == nil || !strings.HasPrefix(err.Error(), project+": host app web: ") {
		t.Errorf("%v", err)
	}
	if err := child.Process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("it got a signal: %v", err)
	}
}

func TestProxyStaleRecord(t *testing.T) {
	dir := t.TempDir()
	state.SetProxyStale(dir, []string{"api"})
	// a process with no identity is not "still running from before"
	if got := state.ProxyStaleApps(dir, map[string]state.HostProc{"api": {PID: 1}}); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
	state.SetProxyStale(dir, nil)
}
