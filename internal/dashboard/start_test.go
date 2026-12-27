package dashboard_test

import (
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// rescan makes the server look at the repositories again, and waits for it.
func (e *browserEnv) rescan() {
	e.srv.Wait()
	e.srv.RescanAfter = time.Nanosecond
	e.get("/api/repos")
	e.srv.Wait()
}

func TestStartDialogEndpoint(t *testing.T) {
	e := newBrowserEnv(t)
	if rec := e.get("/fragments/start"); rec.Code != 204 || rec.Body.Len() != 0 {
		t.Errorf("without a repository: %d %s", rec.Code, rec.Body)
	}
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-02T03:04:05Z") // with the same age, they come by name
	unknown := scratchRepoAt(t, filepath.Join(e.root, "a-new"))
	e.rescan()
	if body := e.get("/fragments/start").Body.String(); !strings.Contains(body, `data-name="a-new" selected>a-new (not set up)<`) {
		t.Errorf("none can start: %s", body)
	}
	ready, other := e.readyRepo("b-ready"), e.readyRepo("c-ready")
	e.rescan()
	for query, want := range map[string]string{
		"": ready, "?last=/gone": ready, "?last=" + other: other, "?repo=" + other + "&last=" + ready: other, "?last=" + unknown: unknown, "?repo=" + unknown: unknown, "?repo=/gone": "", "?repo=/gone&last=" + ready: "",
	} {
		rec := e.get("/fragments/start" + query)
		body := rec.Body.String()
		if want == "" {
			if rec.Code != 404 || !strings.HasPrefix(body, "This repository is not in the folders that stackfork scans.") {
				t.Errorf("%s: %d %s", query, rec.Code, body)
			}
			continue
		}
		if rec.Code != 200 || strings.Count(body, " selected>") != 1 || !strings.Contains(body, fmt.Sprintf("<option value=%q data-name=%q selected>", want, filepath.Base(want))) || strings.Count(body, "<option ") != 3 {
			t.Errorf("%q: %d %s", query, rec.Code, body)
		}
		if set := strings.Contains(body, `id="start-do"`); set != (want != unknown) || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%q: %s", query, body)
		}
	}
}

// A guess does not begin where every branch runs, when another repository has one to start.
func TestStartDialogBeginsWhereABranchIsLeft(t *testing.T) {
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-02T03:04:05Z") // with the same age, they come by name
	for run, want := range map[string]string{
		// query > the repository that is chosen
		"a c":   ">b, last=a>b, last=c>b, last=b>b, repo=a>a, last=d>d",
		"b":     ">a, last=b>a, last=c>c",
		"a b c": ">a, last=c>c, last=d>d",
	} {
		e := newBrowserEnv(t)
		for _, name := range []string{"a", "b", "c"} {
			e.readyRepo(name)
		}
		scratchRepoAt(t, filepath.Join(e.root, "d")) // nobody set it up
		var rows []string
		for _, name := range strings.Fields(run) {
			root := filepath.Join(e.root, name)
			project, err := identity.ProjectName(root, "main")
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(e.newDir, project)
			if err := errors.Join(os.MkdirAll(dir, 0o700),
				state.WritePrivate(filepath.Join(dir, "manifest.json"), &state.Manifest{Project: project, Root: root, Branch: "main", Files: []string{"compose.yaml"}}),
				state.WritePrivate(filepath.Join(dir, "compose.json"), map[string]any{"services": map[string]any{"db": map[string]any{"image": "postgres:17"}}})); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, fmt.Sprintf(`{"State": "running", "Status": "Up 5 minutes", "Labels": "com.docker.compose.project=%s,com.docker.compose.service=db,io.stackfork.root=%s"}`, project, root))
		}
		t.Setenv("DOCKER_FAKE_PS_ALL", strings.Join(rows, "\n"))
		e.rescan()
		for _, c := range strings.Split(want, ", ") {
			query, name, _ := strings.Cut(c, ">")
			if key, of, ok := strings.Cut(query, "="); ok {
				query = "?" + key + "=" + filepath.Join(e.root, of)
			}
			if body := e.get("/fragments/start" + query).Body.String(); !strings.Contains(body, fmt.Sprintf("data-name=%q selected>", name)) {
				t.Errorf("%s run, %s: %s", run, c, body)
			}
		}
	}
}

// withPlan gives a repository a plan with a command of this machine in hybrid mode only.
func (e *browserEnv) withPlan(repo string) {
	e.t.Helper()
	k := &knowledge.Knowledge{Schema: knowledge.CurrentSchema, Status: knowledge.StatusVerified, Plan: knowledge.Plan{Status: knowledge.PlanRecorded, Steps: []knowledge.Step{
		{ID: "up", Kind: knowledge.KindComposeUp}, {ID: "web", Kind: knowledge.KindHost, Name: "web", Cmd: "npm run dev", Modes: []string{"hybrid"}}}}}
	if err := verifiedFixture(k).Save(filepath.Join(repo, ".stackfork", "knowledge.json")); err != nil {
		e.t.Fatal(err)
	}
}

func (e *browserEnv) start(body map[string]any) *httptest.ResponseRecorder {
	body["action"] = "start"
	return e.post("/api/actions", body, reqOpts{})
}

// A mode is for one start. The question about the commands of this machine is about the
// ones that this mode runs, and the page hears that it waits for the answer.
func TestStartInAMode(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	e.withPlan(repo)
	gitIn(t, repo, "branch", "idle")
	e.get("/api/repos")
	var modes, asked []string
	e.srv.StartEnv = func(_, _ io.Writer, r dashboard.StartRequest) error {
		modes = append(modes, r.Mode)
		return nil
	}
	old := dashboard.Confirm
	t.Cleanup(func() { dashboard.Confirm = old })
	answer := false
	dashboard.Confirm = func(_, text string) (bool, error) { asked = append(asked, text); return answer, nil }

	for _, mode := range []string{"", "container"} {
		if _, final := ndjson(t, e.start(map[string]any{"repo": repo, "path": repo, "mode": mode}).Body.String()); final["ok"] != true || len(asked) != 0 {
			t.Errorf("%q: %v, asked %q", mode, final, asked)
		}
	}
	lines, final := ndjson(t, e.start(map[string]any{"repo": repo, "path": repo, "mode": "hybrid"}).Body.String())
	if final["cancelled"] != true || len(asked) != 1 || !strings.Contains(asked[0], "npm run dev") || len(lines) > 1 || len(lines) == 1 && !strings.HasPrefix(lines[0], "waiting for your answer in the window of ") {
		t.Errorf("%v %v, asked %q", lines, final, asked)
	}
	answer = true
	if _, final = ndjson(t, e.start(map[string]any{"repo": repo, "branch": "idle", "mode": "hybrid"}).Body.String()); final["ok"] != true || len(asked) != 2 {
		t.Errorf("%v, asked %q", final, asked)
	}
	if got := strings.Join(modes, ","); got != ",container,hybrid" {
		t.Errorf("started in %q", got)
	}

	for _, body := range []map[string]any{{"path": repo, "mode": "other"}, {"branch": "main", "mode": "live"}} {
		body["repo"] = repo
		if rec := e.start(body); rec.Code != 400 || !strings.Contains(rec.Body.String(), "the plan of ready has no mode") {
			t.Errorf("%v: %d %s", body, rec.Code, rec.Body)
		}
	}
	plain := e.readyRepo("plain")
	e.rescan()
	if rec := e.start(map[string]any{"repo": plain, "path": plain, "mode": "hybrid"}); rec.Code != 400 {
		t.Errorf("a plan that runs only in Docker: %d %s", rec.Code, rec.Body)
	}
	if len(modes) != 3 {
		t.Errorf("a refused one started: %q", modes)
	}
}

// The page can show a branch as one without a worktree when it has one by now: a start
// that failed made it, or a person did.
func TestStartABranchThatHasAWorktreeByNow(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	gitIn(t, repo, "branch", "one")
	gitIn(t, repo, "branch", "two")
	e.get("/api/repos")
	gitIn(t, repo, "branch", "later")
	if rec := e.start(map[string]any{"repo": repo, "branch": "later"}); rec.Code != 403 || len(e.started()) != 0 {
		t.Errorf("a branch that the scan does not know: %d %s", rec.Code, rec.Body)
	}
	elsewhere := filepath.Join(t.TempDir(), "one")
	gitIn(t, repo, "worktree", "add", "-q", elsewhere, "one")
	elsewhere, _ = filepath.EvalSymlinks(elsewhere)
	if lines, final := ndjson(t, e.start(map[string]any{"repo": repo, "branch": "one"}).Body.String()); final["ok"] != true || strings.Contains(strings.Join(lines, "|"), "creating") {
		t.Fatalf("%v %v", lines, final)
	}

	fail := e.srv.StartEnv
	e.srv.StartEnv = func(io.Writer, io.Writer, dashboard.StartRequest) error {
		return errors.New("no compose file")
	}
	if _, final := ndjson(t, e.start(map[string]any{"repo": repo, "branch": "two"}).Body.String()); final["ok"] != false || final["message"] != "no compose file" {
		t.Fatalf("%v", final)
	}
	e.srv.StartEnv = fail
	if _, final := ndjson(t, e.start(map[string]any{"repo": repo, "branch": "two"}).Body.String()); final["ok"] != true {
		t.Fatalf("the second try: %v", final)
	}
	if got := strings.Join(e.started(), "|"); got != elsewhere+"|"+filepath.Join(repo, ".worktrees", "two") {
		t.Errorf("started %s", got)
	}

	// git still knows the worktree of a folder that is gone, and refuses another one. What
	// is in its place by now is not that worktree: an empty folder is a part of the
	// repository around it, and Git would find main there.
	inside := filepath.Join(repo, ".worktrees", "two")
	for name, put := range map[string]func(){
		"nothing": func() {}, "an empty folder": func() { os.Mkdir(inside, 0o755) }, "another repository": func() { os.Remove(inside); scratchRepoAt(t, inside) },
	} {
		if _, err := os.Stat(inside + "-moved"); err != nil {
			if err := os.Rename(inside, inside+"-moved"); err != nil {
				t.Fatal(err)
			}
		}
		put()
		e.rescan()
		if _, final := ndjson(t, e.start(map[string]any{"repo": repo, "branch": "two"}).Body.String()); final["ok"] != false || !strings.Contains(fmt.Sprint(final["message"]), map[bool]string{true: "worktree prune", false: "already exists; nothing changed"}[name == "nothing"]) {
			t.Errorf("%s: %v", name, final)
		}
		os.RemoveAll(inside)
	}
	if len(e.started()) != 2 {
		t.Errorf("started %v", e.started())
	}
}

// The start hears which branch of which repository the page means, and the command refuses
// another one.
func TestStartSaysWhichBranch(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	gitIn(t, repo, "branch", "one")
	e.get("/api/repos")
	var got []string
	e.srv.StartEnv = func(_, _ io.Writer, r dashboard.StartRequest) error {
		got = append(got, filepath.Base(r.Checkout)+" "+r.Branch+" of "+filepath.Base(r.Repo)+" "+r.Trigger)
		return nil
	}
	e.start(map[string]any{"repo": repo, "path": repo})
	e.start(map[string]any{"repo": repo, "branch": "one"})
	e.start(map[string]any{"repo": repo, "path": repo, "branch": "shown"}) // the page is older than the scan
	if strings.Join(got, ", ") != "ready main of ready dashboard, one one of ready dashboard, ready shown of ready dashboard" {
		t.Errorf("%q", got)
	}
}

// While one branch starts, another one of the repository can too. The same one cannot,
// and until its worktree is made the repository is busy.
func TestTwoBranchesOfOneRepositoryStart(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	for _, b := range []string{"one", "two"} {
		gitIn(t, repo, "branch", b)
	}
	e.get("/api/repos")
	begun, end := make(chan string), make(chan struct{})
	e.srv.StartEnv = func(_, _ io.Writer, r dashboard.StartRequest) error {
		begun <- filepath.Base(r.Checkout)
		<-end
		return nil
	}
	done := make(chan string, 2)
	for _, b := range []string{"one", "two"} {
		go func() { done <- e.start(map[string]any{"repo": repo, "branch": b}).Body.String() }()
		if got := <-begun; got != b {
			t.Fatalf("%s starts, want %s", got, b)
		}
		if rec := e.start(map[string]any{"repo": repo, "branch": b}); rec.Code != 409 {
			t.Errorf("%s again: %d %s", b, rec.Code, rec.Body)
		}
	}
	// the worktree goes away in the middle: a new one has the same environment, which is busy
	gitIn(t, repo, "worktree", "remove", "--force", filepath.Join(repo, ".worktrees", "two"))
	if lines, final := ndjson(t, e.start(map[string]any{"repo": repo, "branch": "two"}).Body.String()); final["ok"] != false || final["message"] != "another action is still running" || len(lines) != 2 {
		t.Errorf("%v %v", lines, final)
	}
	close(end)
	for range 2 {
		if body := <-done; !strings.Contains(body, `"ok":true`) {
			t.Error(body)
		}
	}
	go func() { <-begun }()
	if rec := e.start(map[string]any{"repo": repo, "branch": "one"}); rec.Code != 200 {
		t.Errorf("its lock stayed: %d %s", rec.Code, rec.Body)
	}
	if rec := e.post("/api/actions", map[string]string{"action": "fetch", "repo": repo}, reqOpts{}); rec.Code != 200 {
		t.Errorf("the lock of the repository stayed: %d %s", rec.Code, rec.Body)
	}
}

// Auto sleep goes on after the start, when the ports are known. One that cannot sleep
// runs all the same, and the answer says why.
func TestStartThatSleepsWhenIdle(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	gitIn(t, repo, "branch", "naps")
	gitIn(t, repo, "branch", "hybrid")
	e.get("/api/repos")
	start := func(branch string, sleep any, apps map[string]state.HostProc) (state.Idle, any) {
		t.Helper()
		dir := ""
		e.srv.StartEnv = func(_, _ io.Writer, r dashboard.StartRequest) error {
			project, d, err := lifecycle.CheckoutInstance(r.Checkout, r.Branch, e.newDir, t.TempDir())
			if err != nil {
				return err
			}
			dir = d
			r.Observer(runs.Event{Project: project, Run: 1, Step: "up", State: runs.StepRunning})
			m := state.Manifest{Root: r.Checkout, Branch: r.Branch, Project: project, Hostname: "x.localhost", WantRunning: true, HostProcs: apps, Ports: []state.PortAlloc{{Service: "web", Target: 3000, Host: 51123}}}
			return errors.Join(os.MkdirAll(dir, 0o700), state.WritePrivate(filepath.Join(dir, "compose.json"), map[string]any{"services": map[string]any{"web": map[string]any{"ports": []any{map[string]any{"target": 3000}}}}}), state.WritePrivate(filepath.Join(dir, "manifest.json"), m))
		}
		body := map[string]any{"repo": repo, "branch": branch}
		if sleep != nil {
			body["sleep"] = sleep
		}
		_, final := ndjson(t, e.start(body).Body.String())
		if final["ok"] != true {
			t.Fatalf("%v", final)
		}
		idle, err := state.ReadIdle(dir)
		if err != nil {
			t.Fatal(err)
		}
		return idle, final["message"]
	}
	steps := []struct {
		sleep   any
		before  int
		minutes int
	}{{false, -1, 0}, {true, -1, 30}, {nil, -1, 30}, {true, 45, 45}, {nil, 45, 45}, {false, 45, 0}, {nil, -1, 0}}
	dir := ""
	for _, c := range steps {
		if c.before >= 0 { // somebody chose it in a terminal
			if err := lifecycle.ConfigureIdle(dir, "on", c.before); err != nil {
				t.Fatal(err)
			}
		}
		idle, said := start("naps", c.sleep, nil)
		if idle.Minutes != c.minutes || said != "started ready" {
			t.Errorf("%+v: %+v, %v", c, idle, said)
		}
		_, dir, _ = lifecycle.CheckoutInstance(filepath.Join(repo, ".worktrees", "naps"), "naps", e.newDir, t.TempDir())
	}
	if idle, said := start("hybrid", true, map[string]state.HostProc{"api": {}}); idle.Minutes != 0 || said != "started ready. Auto sleep: auto sleep needs a Compose HTTP entry with stable ports and no host apps" {
		t.Errorf("%+v, %v", idle, said)
	}
}
