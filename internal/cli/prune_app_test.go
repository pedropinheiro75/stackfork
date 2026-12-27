//go:build !windows

package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/state"
)

// localApp gives an instance a local app that runs: a real process.
func localApp(t *testing.T, base, project string) state.HostProc {
	t.Helper()
	c := exec.Command("sleep", "300")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go c.Wait() //nolint:errcheck // reaped so a stopped host does not read as alive
	t.Cleanup(func() { syscall.Kill(-c.Process.Pid, syscall.SIGKILL) })
	started, err := state.ProcStart(c.Process.Pid)
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	path := filepath.Join(base, project, "manifest.json")
	m, err := state.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	proc := state.HostProc{PID: c.Process.Pid, StartedAt: started, Cmdline: []string{"sleep", "300"}}
	m.HostProcs = map[string]state.HostProc{"web": proc}
	if err := state.WritePrivate(path, m); err != nil {
		t.Fatal(err)
	}
	return proc
}

// An environment can have only a local app that runs. Then no group takes it but the one of
// all of them, and its process ends before stackfork forgets it.
func TestPruneAndALocalApp(t *testing.T) {
	m := newMachine(t)
	mine, orphans := localApp(t, m.base, m.stopped), localApp(t, m.legacy, m.orphan)
	old := time.Now().Add(-48 * time.Hour)
	for _, p := range []string{filepath.Join(m.base, m.stopped, "manifest.json"), filepath.Join(m.base, m.stopped)} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range []string{"--stopped --yes", "--orphaned --yes", "--all --older-than 1h --yes"} {
		out, code, err := runPrune(t, m.base, m.legacy, strings.Fields(args)...)
		if err != nil || code != 0 || strings.Contains(out, m.stopped) || strings.Contains(out, m.orphan) || !up(mine) || !up(orphans) {
			t.Fatalf("%s: code=%d err=%v\n%s", args, code, err, out)
		}
	}
	var gc bytes.Buffer
	if code, err := cmdGC(&gc, &gc, []string{"--apply"}, m.base, m.legacy); err != nil || code != 0 || !strings.Contains(gc.String(), "nothing to collect") || !up(orphans) {
		t.Fatalf("gc: code=%d err=%v\n%s", code, err, gc.String())
	}
	out, _, _ := runPrune(t, m.base, m.legacy)
	row := func(project string) string {
		_, rest, _ := strings.Cut(out, "\n"+project)
		return strings.Join(strings.Fields(strings.SplitN(rest, "\n", 2)[0]), " ")
	}
	for project, state := range map[string]string{m.stopped: "running ", m.orphan: "missing-checkout (running) "} {
		if got := row(project); !strings.HasPrefix(got, state) || !strings.HasSuffix(got, " now all") {
			t.Errorf("%q\n%s", got, out)
		}
	}
	if !strings.Contains(out, "--stopped    0 instance(s)") || !strings.Contains(out, "--orphaned   0 instance(s)") {
		t.Errorf("%s", out)
	}
	if out, _, _ := runPrune(t, m.base, m.legacy, "--json"); strings.Count(out, `"app_running": true`) != 2 {
		t.Errorf("%s", out)
	}
	if out, _, err := runPrune(t, m.base, m.legacy, "--all", "--yes"); err != nil || !strings.Contains(out, "removed "+m.stopped) || !strings.Contains(out, "removed "+m.orphan) || up(mine) || up(orphans) {
		t.Errorf("%v, their apps run: %v %v\n%s", err, up(mine), up(orphans), out)
	}
}

// An environment stays in the list while a local app of it runs: without the record nobody
// finds the process again. The app here is the test itself, which stackfork does not stop.
func TestRemoveKeepsTheRecordOfAnAppThatRuns(t *testing.T) {
	_, root, stateDir, _, dir := forgetFixture(t)
	path := filepath.Join(dir, "manifest.json")
	m, err := state.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	started, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	m.HostProcs = map[string]state.HostProc{"web": {PID: os.Getpid(), StartedAt: started, Cmdline: os.Args}}
	if err := state.WritePrivate(path, m); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "down", "--volumes", "--forget")
	if code != 1 || !strings.Contains(stderr, "the local app web did not stop, so the environment stays in the list") {
		t.Errorf("code=%d stderr=%s", code, stderr)
	}
	if m, err := state.ReadManifest(path); err != nil || m == nil || m.HostProcs["web"].PID != os.Getpid() {
		t.Errorf("nobody finds it again: %+v %v", m, err)
	}
}
