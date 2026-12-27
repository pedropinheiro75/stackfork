package cli

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

var resetSteps = []knowledge.Step{
	{ID: "up", Kind: knowledge.KindComposeUp},
	{ID: "migrate", Kind: knowledge.KindExec, Once: knowledge.OnceSchema, Service: "db", Cmd: "m"},
	{ID: "seed", Kind: knowledge.KindExec, Once: knowledge.OnceData, Service: "db", Cmd: "s"},
}

// resetFixture starts a planned repo once, so a reset has an environment to throw away.
func resetFixture(t *testing.T) (repo, state string, base []string, log string) {
	t.Helper()
	root, state := reposEnv(t)
	repo = planRepo(t, root, resetSteps)
	log = installFakeDocker(t)
	t.Setenv("DOCKER_FAKE_VOLUME_EXIT", "1") // no data volume: the seed runs
	base = []string{"--state-dir", state, "--legacy-state-dir", t.TempDir()}
	if out, e, code := runCLI(t, append(base, "start-env", repo)...); code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
	return repo, state, base, log
}

func dockerLog(log string) string { b, _ := os.ReadFile(log); return string(b) }

// destructive counts the docker calls that remove or recreate something.
func destructive(log string) int {
	l := dockerLog(log)
	return countLines(l, " down ") + countLines(l, " up -d ")
}

func TestResetRecordsTheStepsInOrder(t *testing.T) {
	repo, state, base, log := resetFixture(t)
	before := dockerLog(log)
	out, e, code := runCLI(t, append(base, "--root", repo, "reset", "--yes")...)
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
	r, err := runs.Get(onlyRunDir(t, state), 2)
	if err != nil || r.Command != "reset" || r.Outcome != runs.Succeeded {
		t.Fatalf("%+v %v", r, err)
	}
	want := "sync=succeeded: secrets=skipped:no secrets down=succeeded: prepare=succeeded: up=succeeded: migrate=skipped:ran with the seed seed=succeeded:"
	if got := stepStates(r); got != want {
		t.Fatalf("%s\nwant %s", got, want)
	}
	if r.Retry != "" {
		t.Fatalf("retry on success: %q", r.Retry)
	}
	l := strings.TrimPrefix(dockerLog(log), before)
	d, u := strings.Index(l, " down "), strings.Index(l, " up -d ")
	if d < 0 || u < d || !strings.Contains(l[d:u], "--volumes") || !strings.Contains(l[u:], "--build") {
		t.Fatalf("docker calls:\n%s", l)
	}
	if countLines(l, " config ") != 1 {
		t.Fatalf("prepare must re-render once:\n%s", l)
	}
	if !strings.Contains(out, "started") {
		t.Fatalf("no progress: %s", out)
	}
}

func TestResetIsRetriedByReset(t *testing.T) {
	repo, state, base, _ := resetFixture(t)
	t.Setenv("DOCKER_FAKE_EXIT", "1") // docker compose fails: down fails
	if _, _, code := runCLI(t, append(base, "--root", repo, "reset", "--yes")...); code == 0 {
		t.Fatal("a failing down must fail the reset")
	}
	r, _ := runs.Get(onlyRunDir(t, state), 2)
	if r.Outcome != runs.Failed || !strings.HasSuffix(r.Retry, " reset --yes") {
		t.Fatalf("%+v", r)
	}
}

func TestResetWithoutYesNeedsATerminal(t *testing.T) {
	repo, state, base, log := resetFixture(t)
	before := destructive(log)
	_, e, code := runCLI(t, append(base, "--root", repo, "reset")...)
	if code == 0 || !strings.Contains(e, "--yes") {
		t.Fatalf("%d %s", code, e)
	}
	if destructive(log) != before || len(runFiles(state)) != 1 {
		t.Fatal("a refused reset must change nothing")
	}
}

func askReset(t *testing.T, answers string, args ...string) (out, errOut string, code int) {
	t.Helper()
	oldIn, oldTTY := resetStdin, resetIsTTY
	resetStdin, resetIsTTY = strings.NewReader(answers), func() bool { return true }
	defer func() { resetStdin, resetIsTTY = oldIn, oldTTY }()
	return runCLI(t, args...)
}

func TestResetAsksAndListsTheVolumes(t *testing.T) {
	repo, state, base, log := resetFixture(t)
	t.Setenv("DOCKER_FAKE_VOLUMES", "sf-db-data\nsf-cache\n")
	before := destructive(log)
	out, _, code := askReset(t, "n\n", append(base, "--root", repo, "reset")...)
	if code == 0 || !strings.Contains(out, "sf-db-data") || !strings.Contains(out, "sf-cache") || !strings.Contains(out, "[y/N]") {
		t.Fatalf("%d %s", code, out)
	}
	if destructive(log) != before || len(runFiles(state)) != 1 {
		t.Fatal("answering no must change nothing")
	}
	if _, e, code := askReset(t, "y\n", append(base, "--root", repo, "reset")...); code != 0 {
		t.Fatalf("%d %s", code, e)
	}
	if r, err := runs.Get(onlyRunDir(t, state), 2); err != nil || r.Command != "reset" || r.Outcome != runs.Succeeded {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestResetByInstanceName(t *testing.T) {
	_, state, base, _ := resetFixture(t)
	name := filepath.Base(onlyRunDir(t, state))
	if out, e, code := runCLI(t, append(base, "--instance", name, "reset", "--yes")...); code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
}

// reset keeps the recorded recipe of a project nothing else knows, and the old seed marker does not stop the seed.
func TestResetKeepsThePrepareRecipe(t *testing.T) {
	root, state := reposEnv(t)
	repo := adaptedRepo(t, root) // no knowledge file: the recipe is the adapter file
	log := installFakeDocker(t)
	base := []string{"--state-dir", state, "--legacy-state-dir", t.TempDir()}
	if _, e, code := runCLI(t, append(base, "--root", repo, "prepare", "-f", ".agent-dev/app.compose.yaml")...); code != 0 {
		t.Fatal(e)
	}
	if out, e, code := runCLI(t, append(base, "--root", repo, "reset", "--yes")...); code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
	l := dockerLog(log)
	// one render per prepare, plus the secrets preflight's read-only render in reset
	if countLines(l, " config ") != 3 || countLines(l, " up -d ") != 1 {
		t.Fatalf("%s", l)
	}
}

// behindAndDirty gives repo an upstream one commit ahead and a local edit.
func behindAndDirty(t *testing.T, repo string) {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "origin.git")
	other := filepath.Join(t.TempDir(), "other")
	for _, c := range [][]string{
		{"init", "-q", "--bare", "-b", "main", origin},
		{"-C", repo, "remote", "add", "origin", origin},
		{"-C", repo, "push", "-q", "-u", "origin", "main"},
		{"clone", "-q", origin, other},
		{"-C", other, "-c", "user.email=t@e.x", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "up"},
		{"-C", other, "push", "-q", "origin", "main"},
	} {
		if out, err := exec.Command("git", c...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", c, out)
		}
	}
	os.WriteFile(filepath.Join(repo, "f"), []byte("local edit"), 0o644)
}

// A page that only shows what a reset does asks no remote: that takes seconds, and the
// page has what the last scan knows.
func TestPreviewWithoutSyncAsksNoRemote(t *testing.T) {
	repo, state, base, _ := resetFixture(t)
	behindAndDirty(t, repo)
	upstream := func() string {
		out, err := exec.Command("git", "-C", repo, "rev-parse", "origin/main").Output()
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	before := upstream()
	for _, sync := range []bool{false, true} {
		p, err := PreviewReset(t.Context(), repo, state, base[3], false, sync)
		if err != nil || p.Blocked != sync || (upstream() != before) != sync {
			t.Errorf("sync %v: %+v %v, upstream moved: %v", sync, p, err, upstream() != before)
		}
	}
}

// A person agreed to one environment and to some volumes. By the time of the reset the
// checkout can be on another branch, and a start can have made one more volume.
func TestResetTakesOnlyWhatWasAgreedTo(t *testing.T) {
	repo, state, base, log := resetFixture(t)
	t.Setenv("DOCKER_FAKE_VOLUMES", "sf-x_data\n")
	approved, err := PreviewReset(t.Context(), repo, state, base[3], false, false)
	if err != nil || !slices.Equal(approved.Volumes, []string{"sf-x_data"}) {
		t.Fatalf("%+v %v", approved, err)
	}
	reset := func() error {
		return StartEnv(io.Discard, io.Discard, StartOptions{Checkout: repo, NewStateBase: state, LegacyStateBase: base[3], Reset: true, Current: true, Approved: &approved})
	}
	before := destructive(log)
	t.Setenv("DOCKER_FAKE_VOLUMES", "sf-x_data\nsf-x_later\n")
	if err := reset(); err == nil || !strings.Contains(err.Error(), "more Docker volumes than you confirmed (sf-x_later)") {
		t.Errorf("one more volume: %v", err)
	}
	t.Setenv("DOCKER_FAKE_VOLUMES", "sf-x_data\n")
	if out, err := exec.Command("git", "-C", repo, "checkout", "-q", "-b", "other").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := reset(); err == nil || err.Error() != "the checkout is on other now, and you agreed to reset main; nothing was changed" {
		t.Errorf("another branch: %v", err)
	}
	if destructive(log) != before {
		t.Errorf("something was deleted:\n%s", dockerLog(log))
	}
	if out, err := exec.Command("git", "-C", repo, "checkout", "-q", "main").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	if err := reset(); err != nil || destructive(log) == before {
		t.Errorf("what was agreed to: %v", err)
	}
	os.Truncate(log, 0)
	t.Setenv("DOCKER_FAKE_LATE_VOLUMES", "sf-x_late\n") // while Compose shuts down
	if err := reset(); err == nil || !strings.Contains(err.Error(), "the volume sf-x_late came in the meantime, so it stays") || strings.Contains(dockerLog(log), "volume rm sf-x_late") {
		t.Errorf("one that came later: %v", err)
	}
}

// late answers yes after something changed.
type late struct {
	change func()
	yes    io.Reader
}

func (l *late) Read(b []byte) (int, error) {
	if l.change != nil {
		l.change()
		l.change = nil
	}
	return l.yes.Read(b)
}

// The question in a terminal binds the reset as the one of the page does. --yes asks
// nobody, so it takes what is there.
func TestResetInATerminalTakesOnlyWhatItAskedAbout(t *testing.T) {
	repo, _, base, log := resetFixture(t)
	args := append(base, "--root", repo, "reset")
	oldIn, oldTTY := resetStdin, resetIsTTY
	t.Cleanup(func() { resetStdin, resetIsTTY = oldIn, oldTTY })
	resetIsTTY = func() bool { return true }
	t.Setenv("DOCKER_FAKE_VOLUMES", "sf-x_data\n")
	resetStdin = &late{func() { os.Setenv("DOCKER_FAKE_VOLUMES", "sf-x_data\nsf-x_later\n") }, strings.NewReader("y\n")}
	before := destructive(log)
	out, stderr, code := runCLI(t, args...)
	if code == 0 || !strings.Contains(out+stderr, "more Docker volumes than you confirmed (sf-x_later)") || destructive(log) != before {
		t.Errorf("%d %s %s", code, out, stderr)
	}
	t.Setenv("DOCKER_FAKE_VOLUMES", "sf-x_data\n")
	oldSync, looks := syncRepo, 0
	t.Cleanup(func() { syncRepo = oldSync })
	syncRepo = func(dir string, timeout time.Duration, forward bool) repos.SyncResult {
		if looks++; looks == 2 { // the run itself, after the look of the command
			os.Setenv("DOCKER_FAKE_VOLUMES", "sf-x_data\nsf-x_later\n")
		}
		return oldSync(dir, timeout, forward)
	}
	if out, stderr, code := runCLI(t, append(args, "--yes")...); code != 0 || destructive(log) == before || looks != 2 {
		t.Errorf("%d %d %s %s", code, looks, out, stderr)
	}
}

func TestApprovedReset(t *testing.T) {
	p := lifecycle.ResetPreview{Project: "sf-a", Root: "/r", Volumes: []string{"x"}, Blocked: true, FromMain: true, Fingerprint: "fp"}
	o := approvedReset(p)
	if !o.Reset || o.Checkout != "/r" || !o.Current || !o.FromMain || o.Fingerprint != "fp" || o.Approved == nil || o.Approved.Project != "sf-a" || !slices.Equal(o.Approved.Volumes, []string{"x"}) {
		t.Errorf("%+v", o)
	}
}

func TestResetBlockedSyncAsksAndNeverTouchesTheCode(t *testing.T) {
	repo, state, base, log := resetFixture(t)
	behindAndDirty(t, repo)
	head, _ := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output()
	before := destructive(log)
	args := append(base, "--root", repo, "reset")
	out, _, code := askReset(t, "y\nn\n", args...)
	if code == 0 || !strings.Contains(out, "reset with the current code?") {
		t.Fatalf("%d %s", code, out)
	}
	if destructive(log) != before || len(runFiles(state)) != 1 {
		t.Fatal("declining the current code must change nothing")
	}
	if out, e, code := askReset(t, "y\ny\n", args...); code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
	if got, _ := exec.Command("git", "-C", repo, "rev-parse", "HEAD").Output(); string(got) != string(head) {
		t.Fatal("HEAD moved")
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "f")); string(b) != "local edit" {
		t.Fatal("local edit lost")
	}
}

// Inside the run a blocked sync stops before down unless the caller chose to continue.
func TestResetRunStopsBeforeDownWhenSyncIsBlocked(t *testing.T) {
	repo, state, base, log := resetFixture(t)
	behindAndDirty(t, repo)
	before := destructive(log)
	o := StartOptions{Checkout: repo, NewStateBase: state, LegacyStateBase: base[3], Reset: true, Trigger: "dashboard"}
	err := StartEnv(io.Discard, io.Discard, o)
	if err == nil || !strings.Contains(err.Error(), "current code") {
		t.Fatalf("%v", err)
	}
	if destructive(log) != before {
		t.Fatal("docker was called")
	}
	r, _ := runs.Get(onlyRunDir(t, state), 2)
	if r.Outcome != runs.Failed || !strings.Contains(stepStates(r), "sync=failed") {
		t.Fatalf("%+v", r)
	}
	o.Current = true
	if err := StartEnv(io.Discard, io.Discard, o); err != nil {
		t.Fatal(err)
	}
}

// A reset prepares with what the instance was last prepared with (its files
// and env file), even when knowledge carries a different recipe.
func TestResetPreparesWithTheManifestRecipe(t *testing.T) {
	dir := t.TempDir()
	env := "app.env"
	m := &state.Manifest{Files: []string{"/r/compose.yaml", "/r/override.yaml"}, EnvFile: &env}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	k := &knowledge.Knowledge{Schema: knowledge.CurrentSchema, Status: knowledge.StatusVerified, Plan: knowledge.Plan{Status: knowledge.PlanRecorded,
		Steps: []knowledge.Step{{ID: "prepare", Kind: knowledge.KindPrepare, Args: []string{"-f", "other.yaml"}}, {ID: "up", Kind: knowledge.KindComposeUp}}}}
	if err := verifiedFixture(k).Save(filepath.Join(root, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	args, err := resetPrepareArgs(root, root, dir)
	want := "-f /r/compose.yaml -f /r/override.yaml --env-file app.env"
	if err != nil || strings.Join(args, " ") != want {
		t.Fatalf("got %v %v, want %s", args, err, want)
	}
}

// After a reset deleted the data, the seed runs even when the volume check
// says the data exists (a stack with no named volume reads that way).
func TestResetSeedsEvenWhenTheVolumeCheckSaysDataExists(t *testing.T) {
	repo, state, base, _ := resetFixture(t)
	t.Setenv("DOCKER_FAKE_VOLUME_EXIT", "0") // the check now reports existing data
	out, e, code := runCLI(t, append(base, "--root", repo, "reset", "--yes")...)
	if code != 0 {
		t.Fatalf("%d %s %s", code, out, e)
	}
	r, err := runs.Get(onlyRunDir(t, state), 2)
	if err != nil || !strings.Contains(stepStates(r), "seed=succeeded:") {
		t.Fatalf("%v %s", err, stepStates(r))
	}
}
