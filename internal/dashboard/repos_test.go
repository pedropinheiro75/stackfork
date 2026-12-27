package dashboard_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/cli"
	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
)

const reposPort = 55301
const reposHost = "127.0.0.1:55301"

type browserEnv struct {
	t      *testing.T
	srv    *dashboard.Server
	root   string // scanned root (resolved)
	newDir string
	home   string
	mu     sync.Mutex
	starts []string
	derive map[string]int // DerivePlan calls per checkout
}

func (e *browserEnv) derived(checkout string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.derive[checkout]
}

func (e *browserEnv) started() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string{}, e.starts...)
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir,
		"-c", "user.email=t@e.x", "-c", "user.name=t", "-c", "commit.gpgsign=false"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// scratchRepoAt makes a one-commit repo (main) at dir and returns its
// resolved path.
func scratchRepoAt(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o644)
	gitIn(t, dir, "add", "f")
	gitIn(t, dir, "commit", "-q", "-m", "init")
	r, _ := filepath.EvalSymlinks(dir)
	return r
}

// newBrowserEnv builds a dashboard over temp config/state dirs and a temp
// root that is already configured as a scan root.
func newBrowserEnv(t *testing.T) *browserEnv {
	t.Helper()
	installFakeDocker(t)
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	home, _ := filepath.EvalSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	e := &browserEnv{t: t, newDir: t.TempDir(), home: home}
	e.root, _ = filepath.EvalSymlinks(t.TempDir())
	var out, errBuf bytes.Buffer
	if code := cli.Run([]string{"config", "add-root", e.root}, &out, &errBuf); code != 0 {
		t.Fatalf("add-root: %s", errBuf.String())
	}
	legacy := t.TempDir()
	srv, err := dashboard.New(e.newDir, legacy, "test", reposPort)
	if err != nil {
		t.Fatal(err)
	}
	srv.StartEnv = func(out, errOut io.Writer, r dashboard.StartRequest) error {
		e.mu.Lock()
		e.starts = append(e.starts, r.Checkout)
		e.mu.Unlock()
		io.WriteString(out, "preparing it\nstarting it\n")
		return nil
	}
	e.derive = map[string]int{}
	srv.DerivePlan = func(checkout string, insts []inventory.Instance) (lifecycle.DerivedPlan, error) {
		e.mu.Lock()
		e.derive[checkout]++
		e.mu.Unlock()
		return cli.DerivePlan(cli.DeriveOptions{Checkout: checkout, NewStateBase: e.newDir, LegacyStateBase: legacy, Instances: insts})
	}
	e.srv = srv
	t.Cleanup(srv.Wait)
	return e
}

func (e *browserEnv) readyRepo(name string) string {
	repo := scratchRepoAt(e.t, filepath.Join(e.root, name))
	os.MkdirAll(filepath.Join(repo, ".agent-dev"), 0o755)
	os.WriteFile(filepath.Join(repo, ".agent-dev", "app.compose.yaml"), []byte(fixtureCompose), 0o644)
	if err := verifiedFixture(&knowledge.Knowledge{Status: knowledge.StatusVerified}).Save(filepath.Join(repo, ".stackfork", "knowledge.json")); err != nil {
		e.t.Fatal(err)
	}
	return repo
}

// needsLearnRepo could run (it has an adapter) but nothing verified how.
func (e *browserEnv) needsLearnRepo(name string) string {
	repo := scratchRepoAt(e.t, filepath.Join(e.root, name))
	os.MkdirAll(filepath.Join(repo, ".agent-dev"), 0o755)
	os.WriteFile(filepath.Join(repo, ".agent-dev", "app.compose.yaml"), []byte(fixtureCompose), 0o644)
	return repo
}

type reqOpts struct {
	noToken bool
	origin  string
}

func (e *browserEnv) post(path string, body interface{}, o reqOpts) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", path, bytes.NewReader(b))
	req.Host = reposHost
	if !o.noToken {
		req.Header.Set("X-Stackfork-Token", e.srv.Token)
	}
	req.Header.Set("Origin", "http://"+reposHost)
	if o.origin != "" {
		req.Header.Set("Origin", o.origin)
	}
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (e *browserEnv) get(path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.Host = reposHost
	rec := httptest.NewRecorder()
	e.srv.Handler().ServeHTTP(rec, req)
	return rec
}

// list is the row of each repository.
func (e *browserEnv) list() string { return e.get("/fragments/repos").Body.String() }

// has says what a page lacks, and what it must not have.
func has(t *testing.T, what, page string, want, not []string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(page, w) {
			t.Errorf("%s: missing %q in:\n%s", what, w, page)
		}
	}
	for _, n := range not {
		if strings.Contains(page, n) {
			t.Errorf("%s: has %q:\n%s", what, n, page)
		}
	}
}

func TestReposAPIIsByteIdenticalToCLI(t *testing.T) {
	e := newBrowserEnv(t)
	e.readyRepo("alpha")
	scratchRepoAt(t, filepath.Join(e.root, "Group", "beta"))

	var cliOut, cliErr bytes.Buffer
	if code := cli.Run([]string{"--state-dir", e.newDir, "--legacy-state-dir", t.TempDir(), "repos", "--json"}, &cliOut, &cliErr); code != 0 {
		t.Fatal(cliErr.String())
	}
	rec := e.get("/api/repos")
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != cliOut.String() {
		t.Fatalf("repos --json and /api/repos differ:\ncli: %s\napi: %s", cliOut.String(), rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"readiness": "ready"`) || !strings.Contains(rec.Body.String(), `"group": "Group"`) {
		t.Fatalf("unexpected content: %s", rec.Body.String())
	}
}

func TestRepoActionsRefuseAnythingNotScanned(t *testing.T) {
	e := newBrowserEnv(t)
	ready := e.readyRepo("ready")
	unknown := scratchRepoAt(t, filepath.Join(e.root, "mystery"))
	gitIn(t, ready, "branch", "idle")
	outside := scratchRepoAt(t, filepath.Join(t.TempDir(), "outside"))
	plainDir := filepath.Join(e.root, "not-a-repo")
	os.MkdirAll(plainDir, 0o755)
	e.get("/api/repos") // load the scan

	type req = map[string]string
	cases := []struct {
		name string
		body req
		opts reqOpts
		want int
	}{
		{"no token", req{"action": "start", "repo": ready, "path": ready}, reqOpts{noToken: true}, 403},
		{"foreign origin", req{"action": "start", "repo": ready, "path": ready}, reqOpts{origin: "http://evil.example"}, 403},
		{"repo outside the roots", req{"action": "start", "repo": outside, "path": outside}, reqOpts{}, 403},
		{"folder under a root that is not a repo", req{"action": "fetch", "repo": plainDir}, reqOpts{}, 403},
		{"root itself", req{"action": "fetch", "repo": e.root}, reqOpts{}, 403},
		{"path of another repo", req{"action": "start", "repo": ready, "path": unknown}, reqOpts{}, 403},
		{"path that is not a worktree", req{"action": "start", "repo": ready, "path": filepath.Join(ready, "sub")}, reqOpts{}, 403},
		{"worktree-add by path", req{"action": "worktree-add", "repo": ready, "path": ready}, reqOpts{}, 403},
		{"option-like branch", req{"action": "worktree-add", "repo": ready, "branch": "-x"}, reqOpts{}, 400},
		{"bad ref name", req{"action": "worktree-add", "repo": ready, "branch": "a..b"}, reqOpts{}, 400},
		{"shell metacharacters", req{"action": "start", "repo": ready, "branch": "$(touch pwned)"}, reqOpts{}, 400},
		{"branch not in the scan", req{"action": "worktree-add", "repo": ready, "branch": "ghost"}, reqOpts{}, 403},
		{"start of a branch not in the scan", req{"action": "start", "repo": ready, "branch": "ghost"}, reqOpts{}, 403},
		{"start on an unknown repo", req{"action": "start", "repo": unknown, "path": unknown}, reqOpts{}, 409},
		{"empty action fields", req{"action": "start", "repo": ""}, reqOpts{}, 403},
	}
	for _, c := range cases {
		rec := e.post("/api/actions", c.body, c.opts)
		if rec.Code != c.want {
			t.Errorf("%s: got %d (%s), want %d", c.name, rec.Code, strings.TrimSpace(rec.Body.String()), c.want)
		}
	}
	if got := e.started(); len(got) != 0 {
		t.Fatalf("a refused request started something: %v", got)
	}
	if _, err := os.Stat(filepath.Join(ready, ".worktrees")); err == nil {
		t.Fatal("a refused request created a worktree")
	}
	if _, err := os.Stat("pwned"); err == nil {
		t.Fatal("shell metacharacters were interpreted")
	}
}

func ndjson(t *testing.T, body string) (lines []string, final map[string]interface{}) {
	t.Helper()
	for _, l := range strings.Split(strings.TrimSpace(body), "\n") {
		var m map[string]interface{}
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("not ndjson: %q", l)
		}
		if s, ok := m["line"].(string); ok {
			lines = append(lines, s)
		} else {
			final = m
		}
	}
	return
}

func TestStartExistingWorktreeAndBranchWithoutOne(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("ready")
	gitIn(t, repo, "branch", "idle")
	e.get("/api/repos")

	rec := e.post("/api/actions", map[string]string{"action": "start", "repo": repo, "path": repo}, reqOpts{})
	lines, final := ndjson(t, rec.Body.String())
	if rec.Code != 200 || final["ok"] != true || len(lines) != 2 || lines[0] != "preparing it" {
		t.Fatalf("%d lines=%v final=%v", rec.Code, lines, final)
	}
	if got := e.started(); len(got) != 1 || got[0] != repo {
		t.Fatalf("started %v", got)
	}

	// a branch with no worktree: the worktree is created, then started
	rec = e.post("/api/actions", map[string]string{"action": "start", "repo": repo, "branch": "idle"}, reqOpts{})
	lines, final = ndjson(t, rec.Body.String())
	wt := filepath.Join(repo, ".worktrees", "idle")
	if final["ok"] != true || !strings.Contains(strings.Join(lines, "|"), "created "+wt) {
		t.Fatalf("lines=%v final=%v", lines, final)
	}
	if got := e.started(); len(got) != 2 || got[1] != wt {
		t.Fatalf("started %v", got)
	}
	if _, err := os.Stat(filepath.Join(wt, "f")); err != nil {
		t.Fatal("worktree not created")
	}
}

// A folder in Settings can be a repository itself. The list has it, so each action works on it
// as on the others, until somebody removes the folder.
func TestActionsOnAFolderThatIsARepository(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("")
	e.get("/api/repos")
	start := map[string]string{"action": "start", "repo": repo, "path": repo}
	rec := e.post("/api/actions", start, reqOpts{})
	if _, final := ndjson(t, rec.Body.String()); rec.Code != 200 || final["ok"] != true || strings.Join(e.started(), "|") != repo {
		t.Fatalf("%d %v started %v", rec.Code, final, e.started())
	}
	e.srv.Wait()
	var out, errBuf bytes.Buffer
	if code := cli.Run([]string{"config", "remove-root", repo}, &out, &errBuf); code != 0 {
		t.Fatalf("remove-root: %s", errBuf.String())
	}
	if rec := e.post("/api/actions", start, reqOpts{}); rec.Code != 403 || len(e.started()) != 1 {
		t.Fatalf("the folder is gone from Settings: %d %s started %v", rec.Code, rec.Body, e.started())
	}
}

func TestWorktreeAddAndFetchActions(t *testing.T) {
	e := newBrowserEnv(t)
	repo := scratchRepoAt(t, filepath.Join(e.root, "proj"))
	origin := filepath.Join(t.TempDir(), "origin.git")
	gitIn(t, filepath.Dir(origin), "init", "-q", "--bare", "-b", "main", origin)
	gitIn(t, repo, "remote", "add", "origin", origin)
	gitIn(t, repo, "push", "-q", "-u", "origin", "main")
	gitIn(t, repo, "branch", "idle")
	e.get("/api/repos")

	rec := e.post("/api/actions", map[string]string{"action": "worktree-add", "repo": repo, "branch": "idle"}, reqOpts{})
	var resp struct {
		OK      bool
		Message string
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if rec.Code != 200 || !resp.OK || !strings.Contains(resp.Message, filepath.Join(repo, ".worktrees", "idle")) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if got := e.started(); len(got) != 0 {
		t.Fatalf("worktree-add must not start anything: %v", got)
	}
	rec = e.post("/api/actions", map[string]string{"action": "fetch", "repo": repo}, reqOpts{})
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if rec.Code != 200 || !resp.OK {
		t.Fatalf("fetch: %d %s", rec.Code, rec.Body.String())
	}
}

// The names of folders and branches are what somebody typed: they are text on the page.
func TestRepositoriesEscapeHostileNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows forbids < > \" in folder and branch names, so these names cannot exist there")
	}
	e := newBrowserEnv(t)
	hostile := scratchRepoAt(t, filepath.Join(e.root, `<img src=x onerror=alert(1)>`))
	gitIn(t, hostile, "branch", `x"onmouseover="alert(2)`)
	gitIn(t, hostile, "branch", `<b>bold</b>`)
	for what, body := range map[string]string{"the list": e.list(), "its page": e.page(hostile, "branches")} {
		has(t, what, body, []string{"&lt;img src=x", "&lt;b&gt;bold&lt;/b&gt;", "x&#34;onmouseover="}, []string{"<img src=x", `x"onmouseover=`, "<b>bold</b>", "onerror=alert(1)>"})
	}
}

// A repository that nobody set up has the way to do it. The others start a branch. What
// deletes something is in a menu, asks in macOS, and one button of a view is filled.
func TestRepositoryActions(t *testing.T) {
	e := newBrowserEnv(t)
	ready := e.readyRepo("ready")
	gitIn(t, ready, "worktree", "add", "-q", "-b", "wt", filepath.Join(ready, ".worktrees", "wt"))
	one, two := e.needsLearnRepo("adapted-a"), e.needsLearnRepo("adapted-b")
	e.rescan()
	list, page := e.list(), e.page(ready, "branches")
	has(t, "the list", list, []string{`data-start-branch="` + ready + `"`, `data-key="` + one + `/setup" data-setup="` + one + `"`, `data-key="` + two + `/setup" data-setup="` + two + `"`, "Not set up", "Ready</span>"},
		[]string{`data-start-branch="` + one + `"`, `data-key="` + ready + `/setup"`, "worktree remove"})
	has(t, "the page", page, []string{`menu-item menu-item-danger" tabindex="-1" data-key="rp/` + ready + `/` + ready + `/.worktrees/wt/menu/remove-tree" data-run="git -C `, "no upstream"}, []string{`data-repo-action="remove`})
	menus := regexp.MustCompile(`(?s)<div class="menu" role="menu"[^>]*>.*?</div>`)
	for what, body := range map[string]string{"the list": list, "the page": page} {
		if visible := menus.ReplaceAllString(body, ""); strings.Contains(visible, "danger") {
			t.Errorf("%s: a danger control outside of a menu:\n%s", what, visible)
		}
		if n := strings.Count(body, "btn-primary"); n != 1 {
			t.Errorf("%s: want one filled button, got %d", what, n)
		}
	}
}

// Before somebody chose a folder the list says how, and an empty folder is another thing.
func TestRepositoriesWithoutAny(t *testing.T) {
	installFakeDocker(t)
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	if err := os.Mkdir(filepath.Join(home, "Projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	srv, _ := dashboard.New(t.TempDir(), t.TempDir(), "test", reposPort)
	t.Cleanup(srv.Wait)
	e := &browserEnv{srv: srv, t: t}
	has(t, "no folder", e.list(), []string{`<div class="empty" id="repos-first">`, `<form class="set-add" data-first-folder><input type="text" name="value" class="mono" value="~/Projects"`, `data-copy="stackfork config add-root PATH" data-key="repos/copy"`, `<div data-part="repos-pills"></div>`, `<div data-part="count-repos"></div>`}, []string{"repo-rows"})
	has(t, "settings", e.get("/fragments/settings").Body.String(), []string{"No folder yet."}, nil)
	has(t, "an empty folder", newBrowserEnv(t).list(), []string{`<div class="empty">`, "No repository in your folders", `data-goto="settings" data-key="repos/change"`}, []string{"repos-first", "repo-rows"})
}

// Environments leads from an empty machine to the first branch. Each answer is there at once, also
// while the scan is on its way, and the next poll brings the next step.
func TestTheWayToTheFirstBranch(t *testing.T) {
	e := newBrowserEnv(t)
	e.srv.RescanAfter = time.Nanosecond
	list := func() string {
		body := e.get("/fragments/environments").Body.String()
		e.srv.Wait()
		_, body, _ = strings.Cut(body, `<div data-part="tree-list">`)
		body, _, _ = strings.Cut(body, `<div data-part=`)
		return body
	}
	// The folder is set, and nobody looked in it before the first answer.
	has(t, "looking", list(), []string{"Looking for repositories in"}, []string{"<form"})
	has(t, "an empty folder", list(), []string{"No Git repository in", "data-first-folder"}, []string{"Looking"})
	repo := e.needsLearnRepo("svc")
	list()
	has(t, "a repository", list(), []string{"1 repository in", `data-setup="` + repo + `"`, "Set up svc"}, []string{"data-first-folder", "data-start-branch"})
	if err := verifiedFixture(&knowledge.Knowledge{Status: knowledge.StatusVerified}).Save(filepath.Join(repo, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	list()
	has(t, "its agent is done", list(), []string{"svc is ready", "data-start-branch"}, []string{"data-setup"})
	if rec := e.post("/api/config", map[string]string{"op": "remove-root", "value": e.root}, reqOpts{}); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	has(t, "no folder any more", list(), []string{"stackfork looks for Git repositories in it", "data-first-folder"}, []string{"svc"})
}

// A folder that somebody adds or removes is there at the next look, with what is in it.
func TestAChangeOfTheFoldersShowsAtOnce(t *testing.T) {
	e := newBrowserEnv(t)
	e.srv.RescanAfter = time.Hour // only the change asks for a scan
	e.readyRepo("svc")
	other, _ := filepath.EvalSymlinks(t.TempDir())
	scratchRepoAt(t, filepath.Join(other, "late"))
	scratchRepoAt(t, filepath.Join(other, "stays"))
	settings := func() string {
		rec := e.get("/fragments/settings")
		if !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") || rec.Header().Get("Cache-Control") != "no-store" {
			t.Error(rec.Header())
		}
		return rec.Body.String()
	}
	count := func(dir, text string) string {
		return ` title="` + dir + `">` + dir + `</span><span class="bp-note">` + text + `</span>`
	}
	mine := count(e.root, "1 repository")
	has(t, "before", settings()+e.list(), []string{"svc", mine}, []string{other, "late"})
	for _, c := range []struct {
		op, value string
		want, not []string
	}{
		{"add-root", other, []string{mine, count(other, "2 repositories"), `data-name="late"`}, nil},
		{"add-exclude", "late", []string{count(other, "1 repository")}, []string{`data-name="late"`}},
		{"remove-exclude", "late", []string{`data-name="late"`}, nil},
		{"remove-root", other, []string{`data-name="svc"`}, []string{other, `data-name="late"`}},
	} {
		if rec := e.post("/api/config", map[string]string{"op": c.op, "value": c.value}, reqOpts{}); rec.Code != 200 {
			t.Fatalf("%s: %d %s", c.op, rec.Code, rec.Body)
		}
		has(t, c.op, settings()+e.list(), c.want, c.not)
	}
	// a scan that takes longer than the page waits did not look there yet, and a file that
	// nobody can read has no folders
	path, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(b, []byte(jsonEsc(e.root)), []byte(jsonEsc(other)), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	has(t, "not there yet", settings(), []string{count(other, "Scanning&hellip;")}, []string{e.root})
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	has(t, "a broken file", settings(), []string{"No folder yet."}, []string{other})
}

// The list is what is there now: a browser keeps no copy of it.
func TestRepositoriesAnswer(t *testing.T) {
	rec := newBrowserEnv(t).get("/fragments/repos")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
		t.Errorf("%d %v", rec.Code, rec.Header())
	}
}

func TestConfigAPIValidationAndSecurity(t *testing.T) {
	e := newBrowserEnv(t)
	file := filepath.Join(e.root, "afile")
	os.WriteFile(file, nil, 0o644)
	nested := filepath.Join(e.root, "inner")
	os.MkdirAll(nested, 0o755)
	other, _ := filepath.EvalSymlinks(t.TempDir())

	cfgBytes := func() string {
		out, _, _ := runCLIJSON(t, "config", "get")
		return out
	}
	before := cfgBytes()
	body := func(op, v string) map[string]string { return map[string]string{"op": op, "value": v} }

	if rec := e.post("/api/config", body("add-root", other), reqOpts{noToken: true}); rec.Code != 403 {
		t.Errorf("no token: %d", rec.Code)
	}
	if rec := e.post("/api/config", body("add-root", other), reqOpts{origin: "http://evil.example"}); rec.Code != 403 {
		t.Errorf("foreign origin: %d", rec.Code)
	}
	for name, v := range map[string]string{
		"filesystem root": "/", "bare home": e.home, "tilde home": "~", "missing": filepath.Join(other, "nope"),
		"a file": file, "inside an existing root": nested, "relative": "some/dir", "empty": "",
	} {
		rec := e.post("/api/config", body("add-root", v), reqOpts{})
		if rec.Code != 400 || !strings.Contains(rec.Body.String(), `"ok":false`) {
			t.Errorf("%s: got %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if rec := e.post("/api/config", body("nonsense", ""), reqOpts{}); rec.Code != 400 {
		t.Errorf("unknown op: %d", rec.Code)
	}
	if cfgBytes() != before {
		t.Fatal("a refused request changed the config")
	}

	// a valid root, an exclude and a depth are saved, and the CLI sees them
	for _, c := range [][2]string{{"add-root", other}, {"add-exclude", "Backup"}, {"set-max-depth", "4"}} {
		if rec := e.post("/api/config", body(c[0], c[1]), reqOpts{}); rec.Code != 200 {
			t.Fatalf("%v: %d %s", c, rec.Code, rec.Body.String())
		}
	}
	got := cfgBytes()
	for _, want := range []string{jsonEsc(other), "Backup", `"maxDepth": 4`} {
		if !strings.Contains(got, want) {
			t.Errorf("config get misses %q:\n%s", want, got)
		}
	}
	// removing a root deletes nothing on disk
	if rec := e.post("/api/config", body("remove-root", other), reqOpts{}); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("remove-root touched the disk")
	}
	if strings.Contains(cfgBytes(), other) {
		t.Fatal("root still configured")
	}
}

func runCLIJSON(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var out, errBuf bytes.Buffer
	code := cli.Run(args, &out, &errBuf)
	return out.String(), errBuf.String(), code
}
