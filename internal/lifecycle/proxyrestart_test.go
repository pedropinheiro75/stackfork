package lifecycle

import (
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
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
	err = RestartHostAppsForProxy(io.Discard, "proxy down", newBase, t.TempDir(), nil, nil)
	if err == nil || !strings.HasPrefix(err.Error(), project+": host app web: ") {
		t.Errorf("%v", err)
	}
	if err := child.Process.Signal(syscall.Signal(0)); err != nil {
		t.Errorf("it got a signal: %v", err)
	}
}

// Only an app that a person agreed to restarts. The others keep running, and their card says
// that they have the old address. A plan that is not trusted here wins over a yes.
func TestARestartForTheProxyLeavesWhatNobodyNamed(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no process groups")
	}
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	newBase, legacyBase := t.TempDir(), t.TempDir()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	k := &knowledge.Knowledge{Schema: knowledge.CurrentSchema, Status: knowledge.StatusVerified, Plan: knowledge.Plan{Status: knowledge.PlanRecorded, Steps: []knowledge.Step{
		{ID: "app", Kind: knowledge.KindHost, Name: "app", Cmd: "vite --origin {{url}}"}}}}
	if err := k.Save(filepath.Join(root, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	// It shares the process group of the test: a stop of the plan's app fails and sends no signal.
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { child.Process.Kill(); child.Wait() }) //nolint:errcheck // it is ours
	start, err := state.ProcStart(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	proc := state.HostProc{PID: child.Process.Pid, StartedAt: start, Cmdline: child.Args, Restart: []string{"--", "node", "worker", "{{app.url}}"}}
	apps := map[string]state.HostProc{"app": proc, "late": proc, "mine": proc}
	if start, err = state.ProcStart(os.Getpid()); err != nil {
		t.Fatal(err)
	}
	next := state.HostProc{PID: os.Getpid(), StartedAt: start, Cmdline: os.Args} // alive, and older than the record
	const project = "sf-a-0123456789ab"
	dir := filepath.Join(newBase, project)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), &state.Manifest{Project: project, Root: root, Branch: "main", HostProcs: apps}); err != nil {
		t.Fatal(err)
	}
	var restarted []string
	old := HostRestart
	HostRestart = func(_ io.Writer, _, _, name, _, _ string) error { restarted = append(restarted, name); return nil }
	t.Cleanup(func() { HostRestart = old })

	only := func(names ...string) func(string, string) bool {
		return func(p, app string) bool { return p == project && slices.Contains(names, app) }
	}
	const ok, skip = runs.Succeeded, runs.Skipped
	for _, c := range []struct {
		name          string
		trust         bool
		named         func(project, app string) bool
		restarted     []string
		app, late, my string   // the state of each step
		stale         []string // the apps that the card warns about
		fails         bool
	}{
		{"nobody asked", false, nil, []string{"late", "mine"}, skip, ok, ok, []string{"app"}, false},
		{"one of them", false, only("mine"), []string{"mine"}, skip, skip, ok, []string{"app", "late"}, false},
		{"none", false, only(), nil, skip, skip, skip, []string{"app", "late", "mine"}, false},
		{"a yes is no trust", false, only("app"), nil, skip, skip, skip, []string{"app", "late", "mine"}, false},
		{"a trusted app without a yes", true, only("mine"), []string{"mine"}, skip, skip, ok, []string{"app", "late"}, false},
		{"a trusted app with a yes", true, only("app"), nil, runs.Failed, skip, skip, []string{"late", "mine"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.trust {
				if _, err := TrustHere(newBase, root, k.Plan); err != nil {
					t.Fatal(err)
				}
			}
			restarted = nil
			err := RestartHostAppsForProxy(io.Discard, "proxy down", newBase, legacyBase, nil, c.named)
			if c.fails != (err != nil) || err != nil && !strings.HasPrefix(err.Error(), project+": host app app: ") {
				t.Errorf("error %v, want one: %v", err, c.fails)
			}
			if !slices.Equal(restarted, c.restarted) {
				t.Errorf("restarted %v, want %v", restarted, c.restarted)
			}
			got := map[string]string{}
			if r := runs.Latest(dir); r != nil {
				for _, s := range r.Steps {
					got[s.ID] = s.State
				}
			}
			if want := map[string]string{"app": c.app, "host-late": c.late, "host-mine": c.my}; !reflect.DeepEqual(got, want) {
				t.Errorf("steps %v, want %v", got, want)
			}
			if stale := state.ProxyStaleApps(dir, apps); !slices.Equal(stale, c.stale) {
				t.Errorf("old address %v, want %v", stale, c.stale)
			}
			for _, name := range c.stale { // a restart of one app ends its warning and no other one
				now := maps.Clone(apps)
				now[name] = next
				want := slices.DeleteFunc(slices.Clone(c.stale), func(n string) bool { return n == name })
				if stale := state.ProxyStaleApps(dir, now); !slices.Equal(stale, want) {
					t.Errorf("old address after a restart of %s: %v, want %v", name, stale, want)
				}
			}
		})
	}
}
