package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// forgetFixture prepares one instance with the fake docker and returns what
// the tests below need.
func forgetFixture(t *testing.T) (log, root, stateDir, project, instanceDir string) {
	t.Helper()
	log = installFakeDocker(t)
	root = initRepo(t)
	composePath := filepath.Join(root, "compose.yaml")
	os.WriteFile(composePath, []byte(fixtureCompose), 0o600)
	stateDir = filepath.Join(t.TempDir(), "state")
	m := preparedManifest(t, root, stateDir, "", "-f", composePath)
	return log, root, stateDir, m.Project, filepath.Join(stateDir, m.Project)
}

func fakeLog(log string) string { b, _ := os.ReadFile(log); return string(b) }

func TestDownForgetNeedsVolumes(t *testing.T) {
	log, root, stateDir, _, dir := forgetFixture(t)
	os.Truncate(log, 0)
	_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "down", "--forget")
	if code == 0 || !strings.Contains(stderr, "--volumes") {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	// Run flattens every error to exit 1; the command itself reports a usage error (2).
	var out strings.Builder
	if c, err := cmdUpDownRunExec(&out, &out, "down", []string{"--forget"}, root, "main", "p", dir, stateDir, ""); c != 2 || err == nil {
		t.Fatalf("code=%d err=%v", c, err)
	}
	if strings.Contains(fakeLog(log), "down") {
		t.Fatalf("docker down must not run:\n%s", fakeLog(log))
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("state must stay: %v", err)
	}
}

// What stackfork built for the instance goes after its containers. An image that somebody
// gave a name of its own is not from here.
func TestDownVolumesForgetRemovesInstance(t *testing.T) {
	log := installFakeDocker(t)
	root, stateDir := initRepo(t), filepath.Join(t.TempDir(), "state")
	files := map[string]string{"Dockerfile": "FROM scratch\n", "compose.yaml": "services:\n  web:\n    build: .\n  app:\n    build: .\n  db:\n    image: postgres:17\n"}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	project := preparedManifest(t, root, stateDir, "", "-f", filepath.Join(root, "compose.yaml")).Project
	dir := filepath.Join(stateDir, project)
	os.Truncate(log, 0)
	_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "down", "--volumes", "--forget")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	_, after, ok := strings.Cut(fakeLog(log), "down --remove-orphans --volumes")
	if !ok || strings.Count(after, "image rm") != 1 || !strings.Contains(after, "image rm "+project+"-app:dev "+project+"-web:dev ") {
		t.Fatalf("expected down --volumes, and then the images:\n%s", fakeLog(log))
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("instance state must be gone, stat err=%v", err)
	}
}

func TestDownVolumesWithoutForgetKeepsInstance(t *testing.T) {
	_, root, stateDir, _, dir := forgetFixture(t)
	if _, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "down", "--volumes"); code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		t.Fatalf("state must stay: %v", err)
	}
}

func TestDownForgetKeepsInstanceWhenDownFails(t *testing.T) {
	_, root, stateDir, _, dir := forgetFixture(t)
	t.Setenv("DOCKER_FAKE_EXIT", "1")
	if _, _, code := runCLI(t, "--root", root, "--state-dir", stateDir, "down", "--volumes", "--forget"); code == 0 {
		t.Fatal("expected a failure")
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		t.Fatalf("state must stay when down fails: %v", err)
	}
}

// A removal and a run keep each other out, from any process, until the state is gone.
func TestDownForgetAndARunExcludeEachOther(t *testing.T) {
	log, root, stateDir, project, dir := forgetFixture(t)
	os.Truncate(log, 0)
	rec, err := runs.Begin(dir, runs.Meta{Command: "start-env", Trigger: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "down", "--volumes", "--forget")
	if code == 0 || !strings.Contains(stderr, "another run is in progress for this instance (run 1, start-env from cli") {
		t.Errorf("code=%d stderr=%s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil || strings.Contains(fakeLog(log), " down ") {
		t.Errorf("%v\n%s", err, fakeLog(log))
	}
	rec.Finish(nil)

	// nothing begins between the last look and the end
	m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	remove := func(check func() error) (int, error) {
		return lifecycle.Remove(io.Discard, io.Discard, m.Root, m.Branch, project, dir, stateDir, t.TempDir(), check)
	}
	if _, err := remove(func() error {
		if _, err := runs.Hold(dir); !errors.Is(err, runs.ErrBusy) {
			t.Errorf("a run began: %v", err)
		}
		if !state.Held(filepath.Join(dir, ".lock")) {
			t.Error("another command can change the instance")
		}
		return errors.New("more than you agreed to")
	}); err == nil || err.Error() != "more than you agreed to" || strings.Contains(fakeLog(log), " down ") {
		t.Errorf("%v\n%s", err, fakeLog(log))
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		t.Error(err)
	}
	if code, err := remove(func() error { return nil }); code != 0 || err != nil {
		t.Fatalf("%d %v", code, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("something stays: %v", err)
	}
	rec, err = runs.Begin(dir, runs.Meta{Command: "start-env"})
	if err != nil || rec.ID != 1 {
		t.Fatalf("a new instance begins there: %v", err)
	}
	rec.Finish(nil)
}

// The state goes last to first: what a run of another process wrote there meanwhile stays.
func TestForgettingLeavesWhatCameLater(t *testing.T) {
	_, _, stateDir, _, dir := forgetFixture(t)
	lock, err := runs.Hold(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := lifecycle.ForgetInstance(io.Discard, dir, stateDir, t.TempDir(), lock); err != nil {
		t.Fatal(err)
	}
	lock.Release()
	if entries, err := os.ReadDir(dir); !os.IsNotExist(err) {
		t.Errorf("%v %v", entries, err)
	}
	if err := lifecycle.ForgetInstance(io.Discard, dir, stateDir, t.TempDir()); err != nil {
		t.Errorf("a second time: %v", err)
	}
}

// A start that waits for the end of a removal begins with a new instance.
func TestARunThatWaitsForARemoval(t *testing.T) {
	_, _, stateDir, _, dir := forgetFixture(t)
	lock, err := runs.Hold(dir)
	if err != nil {
		t.Fatal(err)
	}
	began := make(chan *runs.Run)
	go func() {
		rec, err := runs.Begin(dir, runs.Meta{Command: "start-env"})
		if err != nil {
			t.Error(err)
		}
		began <- rec
	}()
	time.Sleep(200 * time.Millisecond) // it tries every 50 ms
	if err := lifecycle.ForgetInstance(io.Discard, dir, stateDir, t.TempDir(), lock); err != nil {
		t.Fatal(err)
	}
	lock.Release()
	rec := <-began
	if rec == nil || rec.ID != 1 || !runs.Busy(dir) {
		t.Fatalf("%+v, busy %v", rec, runs.Busy(dir))
	}
	rec.Finish(nil)
	if _, err := os.Stat(filepath.Join(dir, "runs", "1.json")); err != nil {
		t.Error(err)
	}
}
