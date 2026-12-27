package dashboard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// words is a question as a person reads it: "!" marks what nobody gets back.
func words(v *askView) string {
	if v == nil {
		return "nothing to ask"
	}
	b := []string{v.Title, v.Text}
	for _, l := range v.Lists {
		b = append(b, l.Title+":")
		for _, r := range l.Rows {
			lost := ""
			if r.Lost {
				lost = "!"
			}
			b = append(b, strings.Join(strings.Fields(fmt.Sprintf("  %s %s %s: %s%s", r.Name, r.What, r.Where, r.Note, lost)), " "))
		}
	}
	for _, w := range v.Warnings {
		b = append(b, "Warning: "+w)
	}
	return strings.Join(append(b, strings.Join([]string{v.System, v.Command, v.Hint, v.Do}, " | ")), "\n")
}

// onSystem puts the test on a system with its own window for the last question, or
// without one.
func onSystem(t *testing.T, name string) {
	old := askSystem
	askSystem = func() string { return name }
	t.Cleanup(func() { askSystem = old })
}

// askInst is a branch with something of every kind.
func askInst(t *testing.T) (in inventory.Instance, dir string, info *state.Manifest) {
	t.Helper()
	root := t.TempDir()
	in = inventory.Instance{Project: "sf-a", Root: root, RelRoot: ".worktrees/fix-login", Branch: "fix/login", App: "acme-web", EnvOverrides: 3, View: inventory.View{Live: true}, Services: []inventory.Service{
		{Name: "app", Kind: "node", State: "running", Volumes: []inventory.VolumeMount{{Name: "node_modules"}}},
		{Name: "db", Kind: "postgres", State: "running", Volumes: []inventory.VolumeMount{{Name: "pg-data"}}},
		{Name: "mail", Kind: "mail", State: inventory.ServiceOptional}, {Name: "worker", Kind: "node", State: inventory.StateNotStarted},
		{Name: "host:web", Label: "web", Kind: "host", State: "running", Host: &inventory.HostInfo{}, Planned: true},
		{Name: "host:tunnel", Label: "tunnel", Kind: "host", State: "running", Host: &inventory.HostInfo{}},
	}}
	dir = t.TempDir()
	return in, dir, &state.Manifest{Project: "sf-a", Root: root, Branch: "fix/login", Secrets: map[string]string{"STRIPE_KEY": "op://Dev/stripe/key", "NPM_TOKEN": "env:NPM_TOKEN"}}
}

// withVolumes is a docker that knows only volumes. An id is one without a name, of db.
// With fail it does not answer.
func withVolumes(t *testing.T, fail bool, names ...string) {
	t.Helper()
	dir := t.TempDir()
	end, mounts := "exit 0", ""
	if fail {
		end = "exit 1"
	}
	names = slices.DeleteFunc(names, func(n string) bool {
		if len(n) == 64 {
			mounts = "db\\t" + n + ",sf-a_x\\n"
		}
		return len(n) == 64
	})
	testsupport.FakeExe(t, filepath.Join(dir, "docker"), `#!/bin/sh
case "$*" in *label=com.docker.compose.project=sf-a*) ;; "volume ls --filter name=sf-a_ "*) ;; *) exit 9 ;; esac
case "$1" in volume) printf '%s\n' '`+strings.Join(names, "' '")+`' ;; ps) printf '`+mounts+`' ;; *) exit 9 ;; esac
`+end+"\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestAskRemove(t *testing.T) {
	onSystem(t, "macOS")
	withVolumes(t, false, "sf-a_node_modules", "sf-a_pg-data")
	in, dir, info := askInst(t)
	for range 2 {
		rec, err := runs.Begin(dir, runs.Meta{Command: "up"})
		if err != nil {
			t.Fatal(err)
		}
		rec.Finish(nil)
	}
	ask := func() string {
		t.Helper()
		v, err := askRemove(t.Context(), in, dir, info)
		if err != nil {
			t.Fatal(err)
		}
		return words(v)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(`{"services": {"web": {"image": "sf-a-web:dev"}, "app": {"image": "sf-a-app:dev"}, "db": {"image": "postgres:17"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	want := `Remove fix/login and its data?
The environment of acme-web leaves the list. A later start prepares it again, with an empty database.
Goes away:
Database sf-a_pg-data : its data is lost!
Volume sf-a_node_modules : its data is lost!
Containers app, db : removed
Local apps web, tunnel : stop
Images app, web : removed
Variables 3 overrides : removed
Runs 2 runs with the logs : removed
Stays:
Code .worktrees/fix-login : not touched
Branch fix/login : not touched
Secrets NPM_TOKEN, STRIPE_KEY : kept
macOS |  | To keep the data, use Stop. | Remove`
	if got := ask(); got != want {
		t.Errorf("\n%s\nwant\n%s", got, want)
	}

	// where no window can ask, the command takes the place of the button
	onSystem(t, "")
	in.View.Live = false
	if got := ask(); !strings.HasSuffix(got, "\n | stackfork --instance sf-a down --volumes --forget |  | Remove") {
		t.Errorf("a stopped branch on Linux:\n%s", got)
	}
	in.Services, in.EnvOverrides, info.Secrets = nil, 0, nil
	os.Remove(filepath.Join(dir, "compose.json"))
	withVolumes(t, false)
	if got := ask(); !strings.Contains(got, "leaves the list. A later start prepares it again.\n") || strings.Contains(got, "Images") || strings.Contains(got, "Secrets") || strings.Contains(got, "Variables") || strings.Contains(got, "Containers") {
		t.Errorf("nothing is there:\n%s", got)
	}
	withVolumes(t, false, "sf-a_files")
	if got := ask(); !strings.Contains(got, "with empty volumes.\n") {
		t.Errorf("no database:\n%s", got)
	}
	// a database that nobody gave a volume has one all the same
	in.Services = []inventory.Service{{Name: "db", Kind: "postgres", State: "running"}, {Name: "d", Kind: "node", State: "running"}}
	withVolumes(t, false, "sf-a_files", strings.Repeat("9f", 32))
	if got := ask(); !strings.Contains(got, "with an empty database.\nGoes away:\nDatabase db, without a name (9f9f9f9f9f9f) : its data is lost!\nVolume sf-a_files : its data is lost!\n") {
		t.Errorf("a volume without a name:\n%s", got)
	}
	in.Services = nil

	// a folder that is gone takes the references of the secrets along (ForgetInstance)
	in.Root, info.Secrets = filepath.Join(in.Root, "gone"), map[string]string{"NPM_TOKEN": "env:NPM_TOKEN"}
	if got := ask(); !strings.Contains(got, "leaves the list. Its folder is gone already.\n") || !strings.Contains(got, "\nSecrets NPM_TOKEN : removed\n") || strings.Contains(got, "Stays") {
		t.Errorf("an orphan:\n%s", got)
	}
	withVolumes(t, true)
	if _, err := askRemove(t.Context(), in, dir, info); err == nil {
		t.Error("nobody can say what goes away")
	}
}

func TestAskReset(t *testing.T) {
	onSystem(t, "Windows")
	in, _, info := askInst(t)
	s := &Server{}
	if _, err := s.askReset(t.Context(), in, info, false); err == nil {
		t.Error("this build has no reset")
	}
	var asked string
	preview := lifecycle.ResetPreview{Project: "sf-a", Branch: "fix/login", Volumes: []string{"sf-a_pg-data"}}
	var fail error
	s.ResetPreview = func(_ context.Context, checkout string, fromMain, sync bool) (lifecycle.ResetPreview, error) {
		asked = fmt.Sprint(checkout == in.Root, fromMain, sync)
		return preview, fail
	}
	ask := func(fromMain bool) string {
		t.Helper()
		v, err := s.askReset(t.Context(), in, info, fromMain)
		if err != nil {
			t.Fatal(err)
		}
		return words(v)
	}
	want := `Reset fix/login?
The environment of acme-web starts again from zero, with the code in the worktree.
Goes away:
Database sf-a_pg-data : its data is lost!
Containers app, db : built again
Local apps web : start again
Local apps tunnel : stop
Stays:
Code .worktrees/fix-login : not touched
Variables 3 overrides : kept
Secrets NPM_TOKEN, STRIPE_KEY : kept
Windows |  | To keep the data, use Stop. | Reset`
	if got := ask(false); got != want || asked != "true false false" {
		t.Errorf("asked %s\n%s\nwant\n%s", asked, got, want)
	}

	// what the last scan knows of the checkout
	wt := repos.Worktree{Path: in.Root, Dirty: true}
	scan := func() {
		s.repos.res = &repos.Result{Repos: []repos.Repo{{Path: "/other"}, {Path: "/r", Worktrees: []repos.Worktree{{Path: "/r"}, wt}}}}
	}
	scan()
	if got := ask(false); got != want {
		t.Errorf("local work alone changes nothing:\n%s", got)
	}
	wt = repos.Worktree{Path: in.Root, Behind: 14}
	scan()
	if got := ask(false); !strings.Contains(got, "\nCode .worktrees/fix-login : updated first, 14 commits behind\n") || strings.Contains(got, "Warning") {
		t.Errorf("a clean checkout that is behind:\n%s", got)
	}
	for what, change := range map[string]func(){"dirty": func() { wt.Dirty, wt.Ahead = true, 0 }, "own commits": func() { wt.Dirty, wt.Ahead = false, 1 }} {
		change()
		scan()
		if got := ask(false); !strings.Contains(got, "\nWarning: The branch is 14 commits behind and has local work, so the reset uses the code as it is now.\n") || !strings.Contains(got, ": not touched\n") {
			t.Errorf("%s:\n%s", what, got)
		}
	}

	s.repos.res = nil
	onSystem(t, "")
	preview.Recipe, preview.Aside, preview.Gap = "-f compose.yml -f dev/compose.yml --env-file .env.dev", []string{".env.local", ".stackfork/notes.md"}, "The main checkout uses one more file."
	want = `Reset fix/login from main?
It starts again from zero, and it is prepared the way the main checkout is.
Goes away:
Database sf-a_pg-data : its data is lost!
Containers app, db : built again
Local apps web : start again
Local apps tunnel : stop
Setup compose.yml, dev/compose.yml, .env.dev : replaced by the one of main!
Stays:
Code .worktrees/fix-login : not touched
Local files .env.local, .stackfork/notes.md : moved to .stackfork-aside
Variables 3 overrides : kept
Secrets NPM_TOKEN, STRIPE_KEY : kept
Warning: The main checkout uses one more file.
 | stackfork --root '` + in.Root + `' reset --from-main | To keep the data, use Stop. | Reset from main`
	if got := ask(true); got != want || asked != "true true false" {
		t.Errorf("asked %s\n%s\nwant\n%s", asked, got, want)
	}
	preview.Aside = nil
	if got := ask(true); strings.Contains(got, "Local files") {
		t.Errorf("no file moves aside:\n%s", got)
	}
	in.IsMain = true
	if got := ask(false); !strings.Contains(got, "with the code in the main checkout.") || !strings.Contains(got, `| stackfork --root '`+in.Root+`' reset |`) {
		t.Errorf("the main checkout:\n%s", got)
	}
	fail = errors.New("the main checkout has no prepared instance; start it first")
	if _, err := s.askReset(t.Context(), in, info, true); !errors.Is(err, fail) {
		t.Errorf("%v", err)
	}
	// the row of a branch that its checkout left: a reset would take the data of another one
	fail, preview.Project, preview.Branch = nil, "sf-other", "main"
	for _, fromMain := range []bool{false, true} {
		if v, err := s.askReset(t.Context(), in, info, fromMain); v != nil || err == nil || !strings.HasPrefix(err.Error(), "the checkout is on main now.") {
			t.Errorf("%v %v", v, err)
		}
	}
}

// cascadePlan writes a plan with stop_cascade: api needs db, and web needs api.
func cascadePlan(t *testing.T, root string, on bool) {
	t.Helper()
	k := &knowledge.Knowledge{Schema: knowledge.CurrentSchema, Status: knowledge.StatusVerified, Plan: knowledge.Plan{Status: knowledge.PlanRecorded, StopCascade: on, Steps: []knowledge.Step{
		{ID: "api", Kind: knowledge.KindHost, Name: "api", Cmd: "go run .", DependsOn: []string{"db"}}, {ID: "web", Kind: knowledge.KindHost, Name: "web", Cmd: "npm run dev -- --origin {{url}}", DependsOn: []string{"host:api"}}}}}
	if err := k.Save(filepath.Join(root, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
}

func TestAskStop(t *testing.T) {
	in, dir, _ := askInst(t)
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(`{"services": {"db": {}, "app": {"depends_on": {"db": {}}}, "old": {"depends_on": {"db": {}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	in.Services = []inventory.Service{{Name: "app", Kind: "node", State: "running"}, {Name: "db", Kind: "postgres", State: "running", Volumes: []inventory.VolumeMount{{Name: "pg-data"}}}, {Name: "old", State: "exited"},
		{Name: "host:api", Kind: "host", State: "starting"}, {Name: "host:web", Kind: "host", State: "running"}}
	cascadePlan(t, in.Root, false)
	if got := words(askStop(in, dir, "db")); got != "nothing to ask" {
		t.Errorf("the plan stops db alone:\n%s", got)
	}
	cascadePlan(t, in.Root, true)
	want := `Stop db and what needs it?
The plan of acme-web stops the services that need another one together with it.
Stops:
db in Docker: its data stays
app in Docker: needs db
api on this machine: needs db
web on this machine: needs db
 |  | Start brings all 4 back. | Stop all 4`
	v := askStop(in, dir, "db")
	if got := words(v); got != want || strings.Join(v.Also, " ") != "app host:api host:web" {
		t.Errorf("%v\n%s\nwant\n%s", v.Also, got, want)
	}
	in.Services[0].State = "exited"
	if got := words(askStop(in, dir, "db")); strings.Contains(got, "app in Docker") || !strings.HasSuffix(got, "Start brings the three back. | Stop all three") {
		t.Errorf("one that does not run does not stop:\n%s", got)
	}
	want = `Stop api and what needs it?
The plan of acme-web stops the services that need another one together with it.
Stops:
api on this machine:
web on this machine: needs api
 |  | Start brings both back. | Stop both`
	if got := words(askStop(in, dir, "host:api")); got != want {
		t.Errorf("\n%s\nwant\n%s", got, want)
	}
	for _, alone := range []string{"host:web", "app", "nope"} {
		if got := words(askStop(in, dir, alone)); got != "nothing to ask" {
			t.Errorf("%s:\n%s", alone, got)
		}
	}
}

// The server hands over what the page asked: which reset, which service. Without Docker
// nobody can say what a reset or a removal deletes.
func TestAskOnTheServer(t *testing.T) {
	onSystem(t, "macOS")
	s := silentDockerServer(t)
	dir, root, _, _, err := s.resolveInstance("sf-up")
	if err != nil {
		t.Fatal(err)
	}
	cascadePlan(t, root, true)
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(`{"services": {"db": {}, "web": {"depends_on": {"db": {}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	row := func(service string) string {
		return `{"State": "running", "Status": "Up 5 minutes", "Labels": "com.docker.compose.project=sf-up,com.docker.compose.service=` + service + `,io.stackfork.root=/x"}`
	}
	t.Setenv("FAKE_PS", row("db")+"\n"+row("web"))
	s.ResetPreview = func(context.Context, string, bool, bool) (lifecycle.ResetPreview, error) {
		return lifecycle.ResetPreview{Project: "sf-up", Branch: "main"}, nil
	}
	get := func(query string) string {
		req := httptest.NewRequest("GET", "/fragments/ask?project=sf-up&"+query, nil)
		req.Host = "127.0.0.1:55513"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		title, _, _ := strings.Cut(strings.TrimPrefix(rec.Body.String(), `<div class="ask-head"><div><h2 id="ask-title">`), "</h2>")
		return fmt.Sprint(rec.Code, " ", strings.TrimSpace(title))
	}
	for query, want := range map[string]string{
		"what=reset": "200 Reset main?", "what=reset-main": "200 Reset main from main?", "what=remove": "200 Remove main and its data?",
		"what=stop&service=db": "200 Stop db and what needs it?", "what=stop&service=web": "204 ", "what=stop": "204 ", "what=files": "400 what must be reset, reset-main, remove, prune, stop, proxy or free",
	} {
		if got := get(query); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
	}
	// a service that starts between two looks counts at once
	t.Setenv("FAKE_PS", row("db"))
	if got := get("what=stop&service=db"); got != "204 " {
		t.Errorf("db runs alone: %q", got)
	}
	t.Setenv("FAKE_PS", row("db")+"\n"+row("web"))
	if got := get("what=stop&service=db"); got != "200 Stop db and what needs it?" {
		t.Errorf("web needs db since a moment ago: %q", got)
	}
	if got := get("what=proxy"); got != "204 " {
		t.Errorf("no local app has the address of the proxy: %q", got)
	}
	start, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lifecycle.TrustHere(s.NewStateBase, root, lifecycle.LoadPlan(root, "")); err != nil {
		t.Fatal(err)
	}
	m, _ := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	m.HostProcs = map[string]state.HostProc{"web": {PID: os.Getpid(), StartedAt: start, Cmdline: os.Args}}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	if got := get("what=proxy"); got != "200 Stop the proxy?" {
		t.Errorf("a local app has the address of the proxy: %q", got)
	}

	// what runs now is not asked about, and the proxy leaves its apps alone
	busy := func(what string) {
		t.Helper()
		for _, what := range []string{"reset", "reset-main", "remove"} {
			if got := get("what=" + what); got != "409 "+runInProgress {
				t.Errorf("%s: %q", what, got)
			}
		}
		if got := get("what=proxy"); got != "204 " {
			t.Errorf("%s: %q", what, got)
		}
	}
	rec, err := runs.Begin(dir, runs.Meta{Command: "start-env", Trigger: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	busy("a run of a terminal")
	rec.Finish(nil)
	if !s.tryLockProject("sf-up") {
		t.Fatal("it is free")
	}
	busy("an action of another page")
	s.unlockProject("sf-up")

	t.Setenv("FAKE_PS_EXIT", "1")
	for _, what := range []string{"reset", "reset-main", "remove"} {
		if got := get("what=" + what); got != "409 Docker does not answer. Start Docker, then try again." {
			t.Errorf("%s without Docker: %q", what, got)
		}
	}
}

func TestAskProxy(t *testing.T) {
	inv := inventory.Inventory{Instances: []inventory.Instance{
		{Project: "sf-a", App: "acme-web", Branch: "fix/login", View: inventory.View{State: inventory.StateRunning}},
		{Project: "sf-b", App: "acme-web", Branch: "spike/search", View: inventory.View{State: inventory.StateStopped}}}}
	if got := words(askProxy(inv, map[string][]string{"sf-gone": {"web"}})); got != "nothing to ask" {
		t.Errorf("nobody notices:\n%s", got)
	}
	inv.Instances[1].View.State = inventory.ViewSleeping
	want := `Stop the proxy?
Addresses that end in .localhost do not open until it is back. Ports still work.
Does not wake from its address:
spike/search acme-web: start it by hand
 |  |  | Stop proxy`
	if got := words(askProxy(inv, nil)); got != want {
		t.Errorf("\n%s\nwant\n%s", got, want)
	}
	want = `Stop the proxy?
Addresses that end in .localhost do not open until it is back. Ports still work.
Restarts now, because the address changes:
api acme-web / fix/login: restarts
web acme-web / fix/login: restarts
Does not wake from its address:
spike/search acme-web: start it by hand
 |  |  | Stop proxy`
	if got := words(askProxy(inv, map[string][]string{"sf-a": {"api", "web"}})); got != want {
		t.Errorf("\n%s\nwant\n%s", got, want)
	}
}

// The dialog has the ids that ask.js knows, and escapes what it shows.
func TestAskMarkup(t *testing.T) {
	html := func(v askView) string {
		t.Helper()
		var b strings.Builder
		if err := indexTemplate.ExecuteTemplate(&b, "ask", v); err != nil {
			t.Fatal(err)
		}
		return icons.ReplaceAllString(b.String(), "")
	}
	v := askView{Title: "Remove <b>?", Text: "It goes.", System: "macOS", Hint: "Use Stop.", Do: "Remove", Danger: true, Warnings: []string{"Run `x`."},
		Lists: []askList{{"Goes away", []askRow{{Icon: "database", Name: "Database", What: "<v>", Note: "lost", Lost: true}, {Tile: "node", Name: "app", Where: "in Docker", Note: "stops"}}}, {"Empty", nil}}}
	v.Also = []string{"api", "host:web"}
	if got := html(v); !strings.Contains(got, ` data-also="api host:web">Remove</button>`) {
		t.Errorf("the page sends what it showed:\n%s", got)
	}
	v.Also = nil
	lacks(t, "a removal", html(v), `<h2 id="ask-title">Remove &lt;b&gt;?</h2><p id="ask-text">It goes.</p>`, `data-ask-cancel aria-label="Close"`,
		`<span class="ask-name">Database</span><span class="ask-what mono">&lt;v&gt;</span><span class="ask-note ask-lost">lost</span>`,
		`<span class="tile" data-kind="node">`, `<span class="ask-name">app</span><span class="ask-where">in Docker</span><span class="ask-note">stops</span>`,
		`Run <code>x</code>.`, "macOS asks you once more.", `<p id="ask-status" role="status">Use Stop.</p>`, `id="ask-error" class="form-error" role="alert"`,
		`id="ask-cancel" class="btn btn-ghost" data-ask-cancel`, `id="ask-do" class="btn btn-danger" data-system="macOS">Remove</button>`)
	if got := html(v); strings.Contains(got, "Empty") {
		t.Errorf("a list without a row:\n%s", got)
	}
	if strings.Count(html(v), "ask-warning") != 1 || strings.Index(html(v), "ask-warning") < strings.Index(html(v), "Goes away") {
		t.Errorf("the warning is after the list:\n%s", html(v))
	}
	group := html(askView{Warnings: []string{"It runs."}, Lists: []askList{{"Goes away", []askRow{{Icon: "branch", Name: "acme-web", What: "fix/login"}}}, {"Stays", []askRow{{Icon: "folder"}, {Icon: "branch"}}}}})
	if strings.Count(group, `<section class="ask-part ask-group"><h3>Goes away</h3>`) != 1 || !strings.Contains(group, `<section class="ask-part"><h3>Stays</h3>`) {
		t.Errorf("a group has long names:\n%s", group)
	}
	if strings.Count(group, "ask-warning") != 1 || strings.Index(group, "ask-warning") > strings.Index(group, "Goes away") {
		t.Errorf("a group can be long, and its warning is before it:\n%s", group)
	}
	v.System, v.Command = "", "stackfork x"
	if got := html(v); strings.Contains(got, "ask-do") || !strings.Contains(got, `data-copy="stackfork x"`) || strings.Contains(got, "asks you once more. If") {
		t.Errorf("no window can ask here:\n%s", got)
	}
	v.Command, v.Danger = "", false
	if got := html(v); !strings.Contains(got, `id="ask-do" class="btn">Remove</button>`) || strings.Contains(got, "ask-next") {
		t.Errorf("a stop has no second question:\n%s", got)
	}
}

// A service that needs the one of a stop can start while a person reads the question. The
// page says what it showed, and a stop that would take more along does nothing.
func TestAStopThatGrew(t *testing.T) {
	s := silentDockerServer(t)
	dir, root, _, _, err := s.resolveInstance("sf-up")
	if err != nil {
		t.Fatal(err)
	}
	cascadePlan(t, root, true)
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(`{"services": {"db": {}, "web": {"depends_on": {"db": {}}}, "api": {"depends_on": {"db": {}}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, name := range []string{"db", "web", "api"} {
		rows = append(rows, `{"State": "running", "Status": "Up 5 minutes", "Labels": "com.docker.compose.project=sf-up,com.docker.compose.service=`+name+`,io.stackfork.root=/x"}`)
	}
	t.Setenv("FAKE_PS", rows[0])
	if _, err := s.collect(); err != nil { // the list has only db
		t.Fatal(err)
	}
	t.Setenv("FAKE_PS", strings.Join(rows, "\n"))
	if err := s.grown(actionRequest{Project: "sf-up", Service: "db", Also: &[]string{}}, dir); err == nil {
		t.Error("web started a moment ago")
	}
	for name, c := range map[string]struct {
		also *[]string
		want string
	}{
		"the page showed both":     {&[]string{"web", "api"}, ""},
		"one of two":               {&[]string{"api"}, "web runs now and would stop too. Nothing changed. Try again: the question names it now"},
		"it said that db is alone": {&[]string{}, "api runs now"},
		"nobody looked":            {nil, ""},
	} {
		err := s.grown(actionRequest{Project: "sf-up", Service: "db", Also: c.also}, dir)
		if (err == nil) != (c.want == "") || err != nil && !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	if got := s.runAction(actionRequest{Action: "service-stop", Project: "sf-up", Service: "db", Also: &[]string{}}); got.OK || !strings.Contains(got.Message, "Nothing changed") {
		t.Errorf("%+v", got)
	}
}

// aliveApp is a local app that runs. It shares the process group of the test, so a stop of it
// fails and sends no signal.
func aliveApp(t *testing.T) state.HostProc {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no process groups")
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
	return state.HostProc{PID: child.Process.Pid, StartedAt: start, Cmdline: child.Args, Restart: []string{"--", "vite", "--origin", "{{url}}"}}
}

// withApps writes the local apps of an instance.
func withApps(t *testing.T, dir string, apps map[string]state.HostProc) {
	t.Helper()
	path := filepath.Join(dir, "manifest.json")
	m, err := state.ReadManifest(path)
	if err != nil || m == nil {
		t.Fatal(m, err)
	}
	m.HostProcs = apps
	if err := state.WritePrivate(path, m); err != nil {
		t.Fatal(err)
	}
}

// The last look comes with the lock that a start needs too, so nothing starts between the
// two. Here web starts while the stop waits for its turn.
func TestAStopLooksWithTheLock(t *testing.T) {
	app := aliveApp(t)
	for service, c := range map[string]struct {
		before, after map[string]state.HostProc
		want          string
	}{
		"db":       {nil, map[string]state.HostProc{"api": app}, "api runs now and would stop too"},
		"host:api": {map[string]state.HostProc{"api": app}, map[string]state.HostProc{"api": app, "web": app}, "web runs now and would stop too"},
	} {
		t.Run(service, func(t *testing.T) {
			s := silentDockerServer(t)
			dir, root, _, _, err := s.resolveInstance("sf-up")
			if err != nil {
				t.Fatal(err)
			}
			cascadePlan(t, root, true)
			withApps(t, dir, c.before)
			lock, err := state.AcquireLock(filepath.Join(dir, ".lock"))
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan actionResponse, 1)
			go func() {
				done <- s.runAction(actionRequest{Action: "service-stop", Project: "sf-up", Service: service, Also: &[]string{}})
			}()
			select {
			case got := <-done:
				t.Errorf("it did not wait: %+v", got)
				done <- got
			case <-time.After(700 * time.Millisecond): // a look before the lock is over now
			}
			withApps(t, dir, c.after)
			lock.Release() //nolint:errcheck // a test
			if got := <-done; got.OK || !strings.HasPrefix(got.Message, c.want) {
				t.Errorf("%+v, want %q", got, c.want)
			}
			if lock, err = state.TryLock(filepath.Join(dir, ".lock")); err != nil {
				t.Fatalf("the next action waits for ever: %v", err)
			}
			lock.Release() //nolint:errcheck // a test
		})
	}
}

// A stop of the proxy restarts the local apps that the question named and no other one.
func TestAStopOfTheProxyThatGrew(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	t.Setenv("STACKFORK_PROXY_NAME", "sf-proxy-test-grew")
	t.Setenv("DOCKER_HOST", "unix:///x") // the docker of the test has no context
	t.Setenv("DOCKER_CONTEXT", "")
	app := aliveApp(t)
	s := silentDockerServer(t)
	dir, _, _, _, err := s.resolveInstance("sf-up")
	if err != nil {
		t.Fatal(err)
	}
	withApps(t, dir, map[string]state.HostProc{"web": app})
	req := httptest.NewRequest("GET", "/fragments/ask?what=proxy", nil)
	req.Host = "127.0.0.1:55513"
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), ` data-also="sf-up/web"`) {
		t.Errorf("the page sends back what it showed: %d\n%s", rec.Code, rec.Body)
	}
	stop := func(also ...string) string {
		got := s.runAction(actionRequest{Action: "proxy-down", Also: &also})
		return fmt.Sprint(got.OK, " ", got.Message)
	}
	const all, failed = "true proxy stopped", "; host apps did not all restart: sf-up: host app web: " // this app cannot stop
	if got := stop(); got != "false web runs now and would restart too. Nothing changed. Try again: the question names it now" {
		t.Error(got)
	}
	if got := stop("sf-other/web"); !strings.HasPrefix(got, "false web runs now") {
		t.Error(got)
	}
	if got := stop("sf-up/web"); !strings.HasPrefix(got, all+failed) {
		t.Error(got)
	}
	if got := s.restartForProxy("proxy down", nil); !strings.HasPrefix(got, failed) {
		t.Errorf("nobody asked: %q", got)
	}
	if got := s.restartForProxy("proxy down", &[]string{"sf-upper/web"}); got != "" {
		t.Errorf("the name of another project: %q", got)
	}

	// an app of a run in progress stays as it is, also when the run ends while the proxy stops
	run, err := runs.Begin(dir, runs.Meta{Command: "start-env"})
	if err != nil {
		t.Fatal(err)
	}
	if got := whileTheProxyStops(t, func() string { return stop() }, func() { run.Finish(nil) }); got != all {
		t.Error(got)
	}
}

// whileTheProxyStops runs meanwhile after the last look of a stop of the proxy and before
// the proxy is down. It returns what stop says. The stop is over when this ends, also after a
// t.Fatal in meanwhile, and no wait is for ever.
func whileTheProxyStops(t *testing.T, stop func() string, meanwhile func()) string {
	t.Helper()
	at := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(at, "docker"), `#!/bin/sh
[ "$1" = rm ] || exit 0
end=$(($(date +%s) + 20))
: > "`+at+`/stops"
while [ ! -e "`+at+`/go" ]; do
	[ "$(date +%s)" -lt "$end" ] || { echo "nobody let it go on"; exit 1; }
	sleep 0.02
done
`)
	t.Setenv("PATH", at+string(os.PathListSeparator)+os.Getenv("PATH"))
	const limit = 30 * time.Second // longer than the docker above waits
	release := func() error { return os.WriteFile(filepath.Join(at, "go"), nil, 0o600) }
	done := make(chan string, 1)
	go func() { defer close(done); done <- stop() }()
	defer func() { // before the cleanups take the directory and the PATH away
		release() //nolint:errcheck // the docker gives up by itself
		select {
		case <-done:
		case <-time.After(limit):
			t.Error("the stop of the proxy still runs")
		}
	}()
	for began := time.Now(); ; {
		if _, err := os.Stat(filepath.Join(at, "stops")); err == nil {
			break
		}
		select {
		case got := <-done:
			t.Fatal("it ended before the proxy stopped:", got)
		case <-time.After(10 * time.Millisecond):
		}
		if time.Since(began) > 20*time.Second {
			t.Fatal("the proxy does not stop")
		}
	}
	meanwhile()
	if err := release(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		return got
	case <-time.After(limit):
		t.Fatal("the stop of the proxy has no end")
		return ""
	}
}

// A t.Fatal while the proxy stops leaves no docker behind that waits.
func TestAFailureWhileTheProxyStops(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the docker of the test is a shell script")
	}
	stopped, left := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(left)
		whileTheProxyStops(t, func() string {
			defer close(stopped)
			out, err := exec.Command("docker", "rm").CombinedOutput()
			if err != nil {
				t.Errorf("%v %s", err, out)
			}
			return ""
		}, runtime.Goexit) // what t.Fatal does, without the failure
	}()
	<-left
	select {
	case <-stopped:
	default:
		t.Error("docker still waits")
	}
}

// restartsOf records the local apps that restart, as "PROJECT/web", and restarts none.
func restartsOf(t *testing.T) *[]string {
	t.Helper()
	got, old := &[]string{}, lifecycle.HostRestart
	lifecycle.HostRestart = func(_ io.Writer, _, instanceDir, name, _, _ string) error {
		*got = append(*got, filepath.Base(instanceDir)+"/"+name)
		return nil
	}
	t.Cleanup(func() { lifecycle.HostRestart = old })
	return got
}

// twoApps are two local apps of one branch that both have the address of the proxy.
func twoApps(t *testing.T) (web, api state.HostProc) {
	t.Helper()
	web = aliveApp(t)
	api = web
	api.Restart = []string{"--", "node", "api", "{{web.url}}"}
	return web, api
}

// A yes is for the apps that the question named, not for every app of their branch.
func TestARestartForTheProxyNeedsTheNameOfTheApp(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	web, api := twoApps(t)
	for name, c := range map[string]struct {
		also *[]string
		want []string
	}{
		"nobody asked":                    {nil, []string{"sf-up/api", "sf-up/web"}},
		"the question named nothing":      {&[]string{}, nil},
		"one of two":                      {&[]string{"sf-up/web"}, []string{"sf-up/web"}},
		"the other one":                   {&[]string{"sf-up/api"}, []string{"sf-up/api"}},
		"both":                            {&[]string{"sf-up/web", "sf-up/api"}, []string{"sf-up/api", "sf-up/web"}},
		"another app of the same project": {&[]string{"sf-up/job"}, nil},
		"a part of the name, and more":    {&[]string{"sf-up/we", "sf-up/web2", "sf-up/"}, nil},
		"the same app of another project": {&[]string{"sf-down/web", "sf-down/api"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s := silentDockerServer(t)
			dir, _, _, _, err := s.resolveInstance("sf-up")
			if err != nil {
				t.Fatal(err)
			}
			withApps(t, dir, map[string]state.HostProc{"web": web, "api": api})
			restarted := restartsOf(t)
			if got := s.restartForProxy("proxy down", c.also); got != "" {
				t.Error(got)
			}
			if !slices.Equal(*restarted, c.want) {
				t.Errorf("restarted %v, want %v", *restarted, c.want)
			}
			if s.ActionLocked("sf-up") {
				t.Error("the next action waits for ever")
			}
			if c.also != nil && len(*c.also) == 0 && runs.Latest(dir) != nil {
				t.Error("a run for a branch that nobody named")
			}
		})
	}
}

// An app can start after the last look and before the proxy is down. It keeps running, also
// next to an app that the question named.
func TestAnAppThatStartsWhileTheProxyStops(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	t.Setenv("STACKFORK_PROXY_NAME", "sf-proxy-test-late")
	t.Setenv("DOCKER_HOST", "unix:///x") // the docker of the test has no context
	t.Setenv("DOCKER_CONTEXT", "")
	web, api := twoApps(t)
	for name, c := range map[string]struct {
		before map[string]state.HostProc
		also   *[]string
		want   []string
	}{
		"next to a named one":    {map[string]state.HostProc{"web": web}, &[]string{"sf-up/web"}, []string{"sf-up/web"}},
		"nothing ran before":     {nil, &[]string{}, nil},
		"a page that never asks": {map[string]state.HostProc{"web": web}, nil, []string{"sf-up/api", "sf-up/web"}},
	} {
		t.Run(name, func(t *testing.T) {
			s := silentDockerServer(t)
			dir, _, _, _, err := s.resolveInstance("sf-up")
			if err != nil {
				t.Fatal(err)
			}
			withApps(t, dir, c.before)
			restarted := restartsOf(t)
			got := whileTheProxyStops(t, func() string {
				r := s.runAction(actionRequest{Action: "proxy-down", Also: c.also})
				return fmt.Sprint(r.OK, " ", r.Message)
			}, func() { withApps(t, dir, map[string]state.HostProc{"web": web, "api": api}) })
			if got != "true proxy stopped" {
				t.Error(got)
			}
			if !slices.Equal(*restarted, c.want) {
				t.Errorf("restarted %v, want %v", *restarted, c.want)
			}
		})
	}
}

// Nothing in a preview may keep the page waiting, also not a git that hangs.
func TestAPreviewOfAResetHasAnEnd(t *testing.T) {
	hangs := make(chan struct{})
	defer close(hangs)
	s := &Server{ResetPreview: func(context.Context, string, bool, bool) (lifecycle.ResetPreview, error) {
		<-hangs
		return lifecycle.ResetPreview{}, nil
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := s.previewReset(ctx, "/x", "sf-x", false, true); err == nil || err.Error() != "git or Docker did not answer in time. Try again" {
		t.Errorf("%v", err)
	}
}
