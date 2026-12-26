package dashboard_test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// startedBranch is a prepared branch that a person started, behind a dashboard.
type startedBranch struct {
	t                  *testing.T
	srv                *dashboard.Server
	base, project, log string
}

// newStartedBranch takes the Docker state of each container: running, exited
// (with an error) or done (finished its work).
func newStartedBranch(t *testing.T, compose string, containers map[string]string, change func(dir string, m *state.Manifest)) startedBranch {
	t.Helper()
	base, legacy, project := preparedCompose(t, compose)
	path := filepath.Join(base, project, "manifest.json")
	m, err := state.ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	m.WantRunning = true
	change(filepath.Dir(path), m)
	if err := state.WritePrivate(path, m); err != nil {
		t.Fatal(err)
	}
	var rows []string
	for service, st := range containers {
		row := map[string]string{"State": st, "Status": "Up 5 minutes",
			"Labels": "com.docker.compose.project=" + project + ",com.docker.compose.service=" + service + ",io.stackfork.root=" + m.Root}
		switch st {
		case "exited":
			row["Status"] = "Exited (1) 5 minutes ago"
		case "done":
			row["State"], row["Status"] = "exited", "Exited (0) 5 minutes ago"
		}
		b, _ := json.Marshal(row)
		rows = append(rows, string(b))
	}
	t.Setenv("DOCKER_FAKE_PS_ALL", strings.Join(rows, "\n"))
	b := startedBranch{t: t, base: base, project: project, log: filepath.Join(t.TempDir(), "docker.log")}
	t.Setenv("DOCKER_FAKE_LOG", b.log)
	if b.srv, err = dashboard.New(base, legacy, "test", 55907); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b startedBranch) view() inventory.View {
	b.t.Helper()
	inv, err := inventory.Collect(inventory.Options{NewStateBase: b.base, LegacyStateBase: b.t.TempDir(), Version: "test"})
	if err != nil || len(inv.Instances) != 1 {
		b.t.Fatal(inv, err)
	}
	return inv.Instances[0].View
}

// send posts an action of the view as the page does.
func (b startedBranch) send(a inventory.Action) actionResponseFixture {
	b.t.Helper()
	code, resp := postAction(b.t, b.srv, "127.0.0.1:55907", actionRequestFixture{Action: a.ID, Project: b.project, Service: a.Service})
	if code != 200 {
		b.t.Fatalf("%+v: status %d %+v", a, code, resp)
	}
	return resp
}

func (b startedBranch) docker() string {
	out, _ := os.ReadFile(b.log)
	return string(out)
}

const profileCompose = `services:
  db: {image: postgres:17}
  mail: {image: mailpit, profiles: [dev]}
`

// Start brings back what the last start asked for, and so does the resume after
// a Docker restart. When that does not help, the branch still says what is down.
func TestStartKeepsTheProfilesOfTheLastStart(t *testing.T) {
	b := newStartedBranch(t, profileCompose, map[string]string{"db": "running", "mail": "exited"}, func(_ string, m *state.Manifest) { m.UpProfiles = []string{"dev"} })
	before := b.view()
	if before.Line() != "partial (mail is down)" || before.Actions[0].ID != inventory.ActUp {
		t.Fatalf("%+v", before)
	}
	for name, start := range map[string]func() (bool, string){
		"Start":  func() (bool, string) { r := b.send(before.Actions[0]); return r.OK, r.Message },
		"resume": func() (bool, string) { return b.srv.ResumeUp(b.project) },
	} {
		if err := os.WriteFile(b.log, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if ok, msg := start(); !ok {
			t.Fatalf("%s: %s", name, msg)
		}
		if log := b.docker(); !strings.Contains(log, " --profile dev up -d ") {
			t.Errorf("%s left the profile out:\n%s", name, log)
		}
		if after := b.view(); after.Line() != before.Line() {
			t.Errorf("mail is still down after the %s, and the branch reads %s", name, after.Line())
		}
	}
	t.Setenv("DOCKER_FAKE_EXIT", "1")
	if resp := b.send(before.Actions[0]); resp.OK {
		t.Fatal("the up must fail")
	}
	if r := runs.Latest(filepath.Join(b.base, b.project)); r == nil || r.Retry != "stackfork --instance "+b.project+" up --profile dev" {
		t.Errorf("the Retry of a failed Start: %+v", r)
	}
}

// A resume starts what the mode starts and records it. The container that a
// local app replaces stays down, and the branch does not miss it.
func TestResumeDoesNotMissWhatHybridModeReplaces(t *testing.T) {
	b := newStartedBranch(t, "services:\n  app: {image: acme-web}\n  db: {image: postgres:17}\n", map[string]string{"db": "running", "app": "exited"}, func(_ string, m *state.Manifest) {
		hybridPlan(t, m.Root, "web")
		setMode(t, m.Root, "hybrid")
	})
	if line := b.view().Line(); line != "partial (app is down)" {
		t.Fatalf("the last start was one of every service, and the branch reads %s", line)
	}
	if ok, msg := b.srv.ResumeUp(b.project); !ok {
		t.Fatal(msg)
	}
	if line := b.view().Line(); line != "running" {
		t.Errorf("the resume left app out on purpose, and the branch reads %s", line)
	}
}

const restartCompose = `services:
  db: {image: postgres:17}
  web: {image: acme-web, depends_on: {migrate: {condition: service_completed_successfully}}}
  migrate: {image: acme-web}
  queue: {image: rabbitmq}
  mail: {image: mailpit, profiles: [dev]}
`

// Restart of the branch reaches Docker with the services that it has, and then
// the local servers. Without Docker it does not restart half of the branch.
func TestRestartOfTheWholeBranch(t *testing.T) {
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Skip("no process start time on this platform")
	}
	b := newStartedBranch(t, restartCompose, map[string]string{"db": "running", "web": "running", "migrate": "done", "queue": "running"}, func(dir string, m *state.Manifest) {
		m.HostProcs = map[string]state.HostProc{"site": {PID: os.Getpid(), StartedAt: start, Cmdline: os.Args, Port: 40997}}
		if err := state.WriteHostRecord(dir, state.HostRecord{Name: "site", PID: os.Getpid(), SupervisorPID: os.Getpid(), Listened: true}); err != nil {
			t.Fatal(err)
		}
	})
	var restarted []string
	old := lifecycle.HostRestart
	lifecycle.HostRestart = func(_ io.Writer, _, _, name, _, _ string) error { restarted = append(restarted, name); return nil }
	defer func() { lifecycle.HostRestart = old }()

	view := b.view()
	restart := view.Actions[len(view.Actions)-1]
	if restart.ID != inventory.ActRestart || restart.Service != "" {
		t.Fatalf("%s offers %+v", view.Line(), view.Actions)
	}
	if resp := b.send(restart); !resp.OK {
		t.Fatalf("%+v", resp)
	}
	if log := b.docker(); !strings.Contains(log, " restart db queue web\n") || strings.Join(restarted, " ") != "site" {
		t.Errorf("restarted apps %v, docker:\n%s", restarted, log)
	}

	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\nexit 1\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if b.srv, err = dashboard.New(b.base, t.TempDir(), "test", 55907); err != nil { // no inventory from before
		t.Fatal(err)
	}
	if resp := b.send(restart); resp.OK || !strings.Contains(resp.Message, "Docker does not answer") || len(restarted) != 1 {
		t.Errorf("without Docker: %+v, restarted apps %v", resp, restarted)
	}
}

// With nothing to restart the request says so, and Docker gets no restart.
func TestRestartOfAStoppedBranchIsRefused(t *testing.T) {
	b := newStartedBranch(t, profileCompose, nil, func(string, *state.Manifest) {})
	if resp := b.send(inventory.Action{ID: inventory.ActRestart}); resp.OK || !strings.Contains(resp.Message, "nothing runs here to restart") {
		t.Errorf("%+v", resp)
	}
	if log := b.docker(); strings.Contains(log, " restart") {
		t.Errorf("docker was called:\n%s", log)
	}
}
