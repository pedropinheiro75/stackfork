package dashboard

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
		{Name: "host:web", Label: "web", Kind: "host", State: "running", Host: &inventory.HostInfo{}},
	}}
	dir = t.TempDir()
	return in, dir, &state.Manifest{Project: "sf-a", Root: root, Branch: "fix/login", Secrets: map[string]string{"STRIPE_KEY": "op://Dev/stripe/key", "NPM_TOKEN": "env:NPM_TOKEN"}}
}

// withVolumes is a docker that knows only volumes. With fail it does not answer.
func withVolumes(t *testing.T, fail bool, names ...string) {
	t.Helper()
	dir := t.TempDir()
	end := "exit 0"
	if fail {
		end = "exit 1"
	}
	testsupport.FakeExe(t, filepath.Join(dir, "docker"), "#!/bin/sh\n[ \"$1 $2 $4\" = 'volume ls label=com.docker.compose.project=sf-a' ] || exit 9\nprintf '%s\\n' '"+strings.Join(names, "' '")+"'\n"+end+"\n")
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
	want := `Remove fix/login and its data?
The environment of acme-web leaves the list. A later start prepares it again, with an empty database.
Goes away:
Database sf-a_pg-data : its data is lost!
Volume sf-a_node_modules : its data is lost!
Containers app, db : removed
Local apps web : stop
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
	withVolumes(t, false)
	if got := ask(); !strings.Contains(got, "leaves the list. A later start prepares it again.\n") || strings.Contains(got, "Secrets") || strings.Contains(got, "Variables") || strings.Contains(got, "Containers") {
		t.Errorf("nothing is there:\n%s", got)
	}
	withVolumes(t, false, "sf-a_files")
	if got := ask(); !strings.Contains(got, "with empty volumes.\n") {
		t.Errorf("no database:\n%s", got)
	}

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
	preview := lifecycle.ResetPreview{Volumes: []string{"sf-a_pg-data"}}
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
	if got := words(askStop(in, dir, "db")); got != want {
		t.Errorf("\n%s\nwant\n%s", got, want)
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
		return lifecycle.ResetPreview{}, nil
	}
	get := func(query string) string {
		s.cache.stale()
		req := httptest.NewRequest("GET", "/fragments/ask?project=sf-up&"+query, nil)
		req.Host = "127.0.0.1:55513"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		title, _, _ := strings.Cut(strings.TrimPrefix(rec.Body.String(), `<div class="ask-head"><div><h2 id="ask-title">`), "</h2>")
		return fmt.Sprint(rec.Code, " ", strings.TrimSpace(title))
	}
	for query, want := range map[string]string{
		"what=reset": "200 Reset main?", "what=reset-main": "200 Reset main from main?", "what=remove": "200 Remove main and its data?",
		"what=stop&service=db": "200 Stop db and what needs it?", "what=stop&service=web": "204 ", "what=stop": "204 ", "what=files": "400 what must be reset, reset-main, remove, stop or proxy",
	} {
		if got := get(query); got != want {
			t.Errorf("%s: %q, want %q", query, got, want)
		}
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
	lacks(t, "a removal", html(v), `<h2 id="ask-title">Remove &lt;b&gt;?</h2><p id="ask-text">It goes.</p>`, `data-ask-cancel aria-label="Close"`,
		`<span class="ask-name">Database</span><span class="ask-what mono">&lt;v&gt;</span><span class="ask-note ask-lost">lost</span>`,
		`<span class="tile" data-kind="node">`, `<span class="ask-name">app</span><span class="ask-where">in Docker</span><span class="ask-note">stops</span>`,
		`Run <code>x</code>.`, "macOS asks you once more.", `<p id="ask-status" role="status">Use Stop.</p>`, `id="ask-error" class="form-error" role="alert"`,
		`id="ask-cancel" class="btn btn-ghost" data-ask-cancel`, `id="ask-do" class="btn btn-danger" data-system="macOS">Remove</button>`)
	if got := html(v); strings.Contains(got, "Empty") {
		t.Errorf("a list without a row:\n%s", got)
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
