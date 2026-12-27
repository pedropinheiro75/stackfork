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

// What stackfork built for the instance goes after its containers, also an image that only an
// older snapshot had. Its label says whose it is, and one with another name stays.
func TestDownVolumesForgetRemovesInstance(t *testing.T) {
	log, root, stateDir, project, dir := forgetFixture(t)
	t.Setenv("DOCKER_FAKE_IMAGES", project+"-old:dev\n"+project+"-web:dev\n")
	os.Truncate(log, 0)
	_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "down", "--volumes", "--forget")
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, stderr)
	}
	_, after, ok := strings.Cut(fakeLog(log), "down --remove-orphans --volumes")
	if !ok || !strings.Contains(after, "image ls --filter label=com.docker.compose.project="+project+" --filter reference="+project+"-*:dev --format {{.Repository}}:{{.Tag}} \nimage rm "+project+"-old:dev "+project+"-web:dev \n") {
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

// The volumes of an instance are the ones with its label. Its snapshot can have fewer.
func TestDownVolumesTakesTheOnesOfAnOlderSnapshot(t *testing.T) {
	log, root, stateDir, project, dir := forgetFixture(t)
	t.Setenv("DOCKER_FAKE_VOLUMES", project+"_old\n")
	for _, c := range []struct {
		args string
		goes bool
	}{{"down", false}, {"down --volumes", true}, {"down --volumes --forget", true}} {
		os.Truncate(log, 0)
		if _, stderr, code := runCLI(t, append([]string{"--root", root, "--state-dir", stateDir}, strings.Fields(c.args)...)...); code != 0 {
			t.Fatalf("%s: code=%d stderr=%s", c.args, code, stderr)
		}
		if _, after, ok := strings.Cut(fakeLog(log), " down --remove-orphans"); !ok || strings.Contains(after, "volume rm "+project+"_old") != c.goes {
			t.Errorf("%s:\n%s", c.args, fakeLog(log))
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("stackfork still knows it: %v", err)
	}
}

// A volume that comes while Compose shuts down is not one that anybody agreed to.
func TestDownVolumesLeavesWhatComesMeanwhile(t *testing.T) {
	log, root, stateDir, project, dir := forgetFixture(t)
	t.Setenv("DOCKER_FAKE_VOLUMES", project+"_old\n")
	t.Setenv("DOCKER_FAKE_LATE_VOLUMES", project+"_late\n")
	for _, args := range []string{"down --volumes", "down --volumes --forget"} {
		os.Truncate(log, 0)
		_, stderr, code := runCLI(t, append([]string{"--root", root, "--state-dir", stateDir}, strings.Fields(args)...)...)
		if code == 0 || !strings.Contains(stderr, "the volume "+project+"_late came in the meantime, so it stays") || strings.Contains(fakeLog(log), "volume rm") {
			t.Errorf("%s: code=%d stderr=%s\n%s", args, code, stderr, fakeLog(log))
		}
		if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
			t.Fatalf("%s: a second try needs the record: %v", args, err)
		}
	}
}

// Nothing goes when nobody knows what would go.
func TestDownVolumesNeedsTheList(t *testing.T) {
	log, root, stateDir, _, _ := forgetFixture(t)
	t.Setenv("DOCKER_FAKE_VOLUMES_EXIT", "1")
	for _, args := range []string{"down --volumes", "down --volumes --forget"} {
		os.Truncate(log, 0)
		_, stderr, code := runCLI(t, append([]string{"--root", root, "--state-dir", stateDir}, strings.Fields(args)...)...)
		if code == 0 || !strings.Contains(stderr, "could not list the Docker volumes") || strings.Contains(fakeLog(log), " down ") {
			t.Errorf("%s: code=%d stderr=%s\n%s", args, code, stderr, fakeLog(log))
		}
	}
}

// Without the record nobody removes an image that stays any more.
func TestRemoveKeepsTheRecordOfAnImageThatStays(t *testing.T) {
	_, root, stateDir, project, dir := forgetFixture(t)
	t.Setenv("DOCKER_FAKE_IMAGES", project+"-web:dev\n")
	t.Setenv("DOCKER_FAKE_IMAGE_RM_EXIT", "1")
	remove := func() (string, int) {
		_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "down", "--volumes", "--forget")
		return stderr, code
	}
	if stderr, code := remove(); code != 1 || !strings.Contains(stderr, "the image "+project+"-web:dev stays: exit status 1") {
		t.Errorf("code=%d stderr=%s", code, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		t.Fatalf("a second try needs the record: %v", err)
	}
	t.Setenv("DOCKER_FAKE_IMAGE_RM_EXIT", "0")
	if stderr, code := remove(); code != 0 {
		t.Errorf("code=%d stderr=%s", code, stderr)
	}
}

// Without a snapshot that Compose can read, the labels say what an instance has. A container
// that stackfork did not make stays.
func TestRemoveADamagedInstance(t *testing.T) {
	for what, damage := range map[string]func(path string) error{
		"changed": func(path string) error { return os.WriteFile(path, []byte("{}"), 0o600) },
		"gone":    os.Remove,
	} {
		log, root, stateDir, project, dir := forgetFixture(t)
		if err := damage(filepath.Join(dir, "compose.json")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DOCKER_FAKE_PS_ALL", "c1\t"+root+"\nforeign\t\nc2\t"+root+"\n")
		t.Setenv("DOCKER_FAKE_VOLUMES", project+"_data\n")
		t.Setenv("DOCKER_FAKE_NETWORKS", project+"_default\n")
		t.Setenv("DOCKER_FAKE_IMAGES", project+"-web:dev\n")
		os.Truncate(log, 0)
		if _, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "down", "--volumes"); code == 0 {
			t.Errorf("%s: a down needs the snapshot: %s", what, stderr)
		}
		os.Truncate(log, 0)
		_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "down", "--volumes", "--forget")
		if code != 0 || !strings.Contains(stderr, "the snapshot of "+project+" is damaged") {
			t.Fatalf("%s: code=%d stderr=%s", what, code, stderr)
		}
		label := "--filter label=com.docker.compose.project=" + project
		got := fakeLog(log)
		for _, want := range []string{"ps -a " + label, "rm -f -v c1 c2 ", "volume rm " + project + "_data ", "network rm " + project + "_default ", "image rm " + project + "-web:dev "} {
			_, after, ok := strings.Cut(got, want)
			if !ok {
				t.Errorf("%s: no %q, or too early:\n%s", what, want, fakeLog(log))
			}
			got = after
		}
		if strings.Contains(fakeLog(log), "compose") && strings.Contains(fakeLog(log), " down ") {
			t.Errorf("%s: Compose cannot read it:\n%s", what, fakeLog(log))
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s: stackfork still knows it: %v", what, err)
		}
	}
}

// Where stackfork knows nothing there is nothing to remove, whatever Docker has. A manifest that
// is not the one of the instance is no damaged snapshot.
func TestRemoveNeedsAnInstance(t *testing.T) {
	log, root, stateDir, project, dir := forgetFixture(t)
	t.Setenv("DOCKER_FAKE_PS_ALL", "c1\n")
	t.Setenv("DOCKER_FAKE_VOLUMES", project+"_data\n")
	for _, c := range []struct {
		what   string
		damage func() error
	}{
		{"another instance", func() error {
			return state.WritePrivate(filepath.Join(dir, "manifest.json"), state.Manifest{Project: "sf-other", Root: root, Branch: "main"})
		}},
		{"another checkout", func() error {
			return state.WritePrivate(filepath.Join(dir, "manifest.json"), state.Manifest{Project: project, Root: root + "-2", Branch: "main"})
		}},
		{"another branch", func() error {
			return state.WritePrivate(filepath.Join(dir, "manifest.json"), state.Manifest{Project: project, Root: root, Branch: "fix/login"})
		}},
		{"no manifest", func() error { return os.Remove(filepath.Join(dir, "manifest.json")) }},
		{"nothing", func() error { return os.RemoveAll(dir) }},
	} {
		if err := c.damage(); err != nil {
			t.Fatal(err)
		}
		os.Truncate(log, 0)
		_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "down", "--volumes", "--forget")
		if code == 0 || strings.Contains(fakeLog(log), "rm ") || strings.Contains(stderr, "removed") {
			t.Errorf("%s: code=%d %s\n%s", c.what, code, stderr, fakeLog(log))
		}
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
		return lifecycle.Remove(io.Discard, io.Discard, m.Root, m.Branch, project, dir, stateDir, t.TempDir(), nil, check)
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
