package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dockerdisk"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// group is a server with four environments: up runs, login and search do not, and the
// checkout of gone is no more. Its docker writes down what goes, and fails for a project with a
// file fail-PROJECT. The name of a project has a hash, so the tests use short names.
type group struct {
	*Server
	t        *testing.T
	dir      string
	projects map[string]string // by the short name
	short    *strings.Replacer
}

func groupServer(t *testing.T) *group {
	t.Helper()
	g := &group{t: t, dir: t.TempDir(), projects: map[string]string{}}
	testsupport.FakeExe(t, filepath.Join(g.dir, "docker"), `#!/bin/sh
cd "$DOCKER_TEST_DIR" || exit 1
all=$*
label=${all#*label=com.docker.compose.project=}; label=${label%% *}
case "$*" in
"context inspect") echo '[{"Endpoints":{"docker":{"Host":"unix:///var/run/docker.sock"}}}]' ;;
"ps --all --format json") [ ! -e away ] || { echo "Cannot connect to the Docker daemon" >&2; exit 1; }; cat ps ;;
"volume ls --filter label=com.docker.compose.project --format"*) [ ! -e bad-volumes ] || exit 1; cat volumes ;;
"ps -a --no-trunc --filter label=com.docker.compose.project --format"*) cat mounts ;;
"volume ls --filter label=com.docker.compose.project="*) sed -n "s/^$label	//p" volumes ;;
"ps -a --no-trunc --filter label=com.docker.compose.project="*) sed -n "s/^$label	//p" mounts ;;
"ps -q --filter label=com.docker.compose.project="*" --filter status=running") sed -n "s/^$label	//p" started ;;
compose*" down "*)
	project=${all#* -p }; project=${project%% *}
	echo "down $project" >> asked
	while [ -e "hold-$project" ]; do sleep 0.02; done
	[ ! -e "fail-$project" ] || { echo "Volume x  Removing" ; cat "fail-$project" >&2; exit 1; } ;;
"image rm"*) echo "$*" >> asked ;;
esac
exit 0
`)
	t.Setenv("DOCKER_TEST_DIR", g.dir)
	t.Setenv("PATH", g.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	base := t.TempDir()
	var short []string
	for name, c := range map[string]struct{ app, branch string }{"up": {"acme-web", "main"}, "login": {"acme-web", "fix/login"}, "search": {"acme-api", "feat/search"}, "gone": {"old", "spike"}} {
		root := filepath.Join(t.TempDir(), c.app)
		if name != "gone" {
			if out, err := exec.Command("git", "init", "-q", "-b", c.branch, root).CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
		}
		project, err := identity.ProjectName(root, c.branch)
		if err != nil {
			t.Fatal(err)
		}
		g.projects[name], short = project, append(short, project, "sf-"+name)
		dir := filepath.Join(base, project)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := state.WritePrivate(filepath.Join(dir, "compose.json"), map[string]any{"services": map[string]any{"db": map[string]any{}, "web": map[string]any{"image": project + "-web:dev"}}}); err != nil {
			t.Fatal(err)
		}
		m := state.Manifest{Project: project, Root: root, Branch: c.branch, Hostname: project + ".localhost"}
		if m.ConfigSHA256, err = state.SHA256File(filepath.Join(dir, "compose.json")); err != nil {
			t.Fatal(err)
		}
		if name == "search" || name == "gone" {
			m.Secrets = map[string]string{"KEY_OF_" + strings.ToUpper(name): "op://Dev/x/key"}
		}
		if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
			t.Fatal(err)
		}
	}
	g.short = strings.NewReplacer(short...)
	g.set("ps", g.runs("up"))
	g.set("started", "sf-up\tc1\n")
	g.set("volumes", "sf-up\tsf-up_db\nsf-login\tsf-login_db\nsf-login\tsf-login_files\nsf-gone\tsf-gone_db\n")
	g.set("mounts", "sf-login\tdb\t"+volume1+",sf-login_db\nsf-up\tdb\tsf-up_db\n")
	var err error
	if g.Server, err = New(base, t.TempDir(), "test", 55514); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Close)
	return g
}

// long puts the names of the projects in the place of the short ones.
func (g *group) long(text string) string {
	for name, project := range g.projects {
		text = strings.ReplaceAll(text, "sf-"+name, project)
	}
	return text
}

// set writes a file of docker, or removes it without a text.
func (g *group) set(name, text string) {
	g.t.Helper()
	path := filepath.Join(g.dir, g.long(name))
	if text == "" {
		os.Remove(path)
	} else if err := os.WriteFile(path, []byte(g.long(text)), 0o600); err != nil {
		g.t.Fatal(err)
	}
}

// asked is what docker took away since the last time.
func (g *group) asked() string {
	b, _ := os.ReadFile(filepath.Join(g.dir, "asked"))
	os.Remove(filepath.Join(g.dir, "asked"))
	return g.short.Replace(strings.Join(strings.Split(strings.TrimSpace(string(b)), "\n"), ", "))
}

// runs is a container of each, as `docker ps` lists it.
func (g *group) runs(names ...string) (rows string) {
	for _, n := range names {
		rows += `{"State": "running", "Status": "Up 5 minutes", "Labels": "com.docker.compose.project=` + g.projects[n] + `,com.docker.compose.service=db,io.stackfork.root=/x"}` + "\n"
	}
	return rows
}

// count is a count of docker with what those environments hold.
func (g *group) count() *dockerdisk.Contents {
	volume := func(size int64) dockerdisk.Volume { return dockerdisk.Volume{Size: size, Known: true} }
	c := &dockerdisk.Contents{Volume: map[string]dockerdisk.Volume{volume1: volume(5 * mb)}, ImageSize: map[string]int64{}}
	for name, size := range map[string]int64{"sf-up_db": 500 * mb, "sf-login_db": 300 * mb, "sf-login_files": 20 * mb, "sf-gone_db": 40 * mb} {
		c.Volume[g.long(name)] = volume(size)
	}
	for name, size := range map[string]int64{"sf-login-web:dev": 200 * mb, "sf-up-web:dev": 100 * mb, "sf-gone-web:dev": 60 * mb} {
		c.ImageSize[g.long(name)] = size
	}
	return c
}

// ask is the question about a scope, from what docker lists now.
func (g *group) ask(scope string) (*askView, error) {
	g.t.Helper()
	g.cache.stale()
	inv, err := g.collect()
	if err != nil {
		g.t.Fatal(err)
	}
	return g.askPrune(g.t.Context(), inv, scope)
}

// The question has every environment of the group with the data that is lost, and what stays.
func TestAskPrune(t *testing.T) {
	onSystem(t, "macOS")
	g := groupServer(t)
	is := func(what, scope, want string) {
		t.Helper()
		v, err := g.ask(scope)
		if err != nil {
			t.Errorf("%s: %v", what, err)
		} else if got := words(v); got != want || !v.Danger {
			t.Errorf("%s:\n%s\nwant\n%s", what, got, want)
		}
	}
	is("nobody counted", "stopped", `Remove 3 stopped environments and their data?
Each one goes with its containers, volumes, images, variables and runs. A later start prepares it again, with empty volumes, unless its branch or checkout is gone.
Goes away:
acme-api feat/search : no volumes
acme-web fix/login : 3 volumes!
old spike : 1 volume!
Secrets KEY_OF_GONE : removed
Stays:
Code every folder and branch : not touched
Secrets KEY_OF_SEARCH : kept
macOS |  |  | Remove 3 environments`)

	g.disk.contents = g.count()
	is("counted", "stopped", `Remove 3 stopped environments and their data?
Each one goes with its containers, volumes, images, variables and runs. A later start prepares it again, with empty volumes, unless its branch or checkout is gone.
Goes away:
acme-api feat/search : no volumes
acme-web fix/login : 3 volumes, 325 MB!
old spike : 1 volume, 40 MB!
Secrets KEY_OF_GONE : removed
Stays:
Code every folder and branch : not touched
Secrets KEY_OF_SEARCH : kept
macOS |  | Frees about 625 MB | Remove 3 environments`)
	if v, err := g.ask("stopped"); err != nil || g.short.Replace(strings.Join(v.Also, " ")) != "sf-search sf-login sf-gone" {
		t.Errorf("%+v %v", v, err)
	}
	is("one that nothing can start again", "orphaned", `Remove 1 environment and its data?
It goes with its containers, volumes, images, variables and runs. Its branch or checkout is gone, so nothing can start it again.
Goes away:
old spike : 1 volume, 40 MB!
Secrets KEY_OF_GONE : removed
Stays:
Code every folder and branch : not touched
macOS |  | Frees about 100 MB | Remove`)
	is("everything", "all", `Remove all 4 environments and their data?
Each one goes with its containers, volumes, images, variables and runs. A later start prepares it again, with empty volumes, unless its branch or checkout is gone.
Goes away:
acme-api feat/search : no volumes
acme-web fix/login : 3 volumes, 325 MB!
acme-web main : 1 volume, 500 MB!
old spike : 1 volume, 40 MB!
Secrets KEY_OF_GONE : removed
Stays:
Code every folder and branch : not touched
Secrets KEY_OF_SEARCH : kept
Warning: One of them runs now, and stops first.
macOS |  | Frees about 1.2 GB | Remove 4 environments`)

	// a size that nobody knows is left out, and so is the sum
	delete(g.disk.contents.Volume, g.long("sf-login_files"))
	if v, _ := g.ask("stopped"); !strings.Contains(words(v), "acme-web fix/login : 3 volumes!\nold spike : 1 volume, 40 MB!\n") || v.Hint != "" {
		t.Errorf("%s", words(v))
	}
	g.disk.contents = g.count()
	g.disk.contents.ImageSize[g.long("sf-login-web:dev")] = -1
	if v, _ := g.ask("stopped"); !strings.Contains(words(v), "3 volumes, 325 MB!") || v.Hint != "" {
		t.Errorf("%s", words(v))
	}
}

// What a run or another action has now stays, and a person hears of it.
func TestAskPruneLeavesWhatIsBusy(t *testing.T) {
	onSystem(t, "macOS")
	g := groupServer(t)
	lock := func(names ...string) {
		t.Helper()
		for _, n := range names {
			if !g.tryLockProject(g.projects[n]) {
				t.Fatalf("%s is not free", n)
			}
		}
	}
	lock("login")
	if v, _ := g.ask("stopped"); v.Title != "Remove 2 stopped environments and their data?" || !slices.Equal(v.Warnings, []string{"acme-web / fix/login is busy now, so it stays."}) || slices.Contains(v.Also, g.projects["login"]) {
		t.Errorf("%s", words(v))
	}
	rec, err := runs.Begin(filepath.Join(g.NewStateBase, g.projects["search"]), runs.Meta{Command: "start-env", Trigger: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := g.ask("all"); v.Title != "Remove 2 environments and their data?" || !slices.Equal(v.Warnings, []string{"One of them runs now, and stops first.", "acme-api / feat/search, acme-web / fix/login are busy now, so they stay."}) {
		t.Errorf("%s", words(v))
	}
	if v, _ := g.ask("stopped"); v.Title != "Remove 1 stopped environment and its data?" || v.Do != "Remove" {
		t.Errorf("%s", words(v))
	}
	lock("gone")
	for scope, want := range map[string]string{"stopped": runInProgress, "orphaned": runInProgress, "none": "service must be stopped, orphaned or all"} {
		if v, err := g.ask(scope); err == nil || err.Error() != want {
			t.Errorf("%s: %v %v", scope, v, err)
		}
	}
	if v, _ := g.ask("all"); v.Title != "Remove 1 environment and its data?" || v.Warnings[0] != "It runs now, and stops first." || !strings.HasSuffix(v.Text, " A later start prepares it again, with empty volumes.") {
		t.Errorf("%s", words(v))
	}
	rec.Finish(nil)
}

func TestAskPruneAboutWhatRuns(t *testing.T) {
	onSystem(t, "macOS")
	g := groupServer(t)
	g.set("ps", g.runs("up", "login", "search", "gone"))
	if _, err := g.ask("stopped"); err == nil || err.Error() != "There is nothing to remove any more." {
		t.Error(err)
	}
	if v, _ := g.ask("all"); !slices.Equal(v.Warnings, []string{"4 of them run now, and stop first."}) {
		t.Errorf("%s", words(v))
	}
	// a local app runs too, also when nothing of it is in Docker
	g.set("ps", "\n")
	withApps(t, filepath.Join(g.NewStateBase, g.projects["login"]), map[string]state.HostProc{"web": aliveApp(t)})
	if v, _ := g.ask("stopped"); v.Title != "Remove 3 stopped environments and their data?" || slices.Contains(v.Also, g.projects["login"]) || len(v.Warnings) != 0 {
		t.Errorf("%s", words(v))
	}
	if v, _ := g.ask("all"); !slices.Equal(v.Warnings, []string{"One of them runs now, and stops first."}) {
		t.Errorf("%s", words(v))
	}

	// the proxy stays, and a person hears of it only when it runs and everything goes
	inv, err := g.collect()
	if err != nil {
		t.Fatal(err)
	}
	for _, running := range []bool{true, false} {
		for _, scope := range []string{"all", "stopped"} {
			inv.Proxy.Running = running
			if v, _ := g.askPrune(t.Context(), inv, scope); strings.Contains(words(v), "Proxy for the next environment : keeps running") != (running && scope == "all") {
				t.Errorf("%s, and the proxy runs: %v\n%s", scope, running, words(v))
			}
		}
	}
	onSystem(t, "")
	if v, _ := g.ask("stopped"); v.System != "" || v.Command != "stackfork prune --stopped" {
		t.Errorf("%s", words(v))
	}
	g.set("bad-volumes", "x")
	if _, err := g.ask("all"); err == nil || !strings.Contains(err.Error(), "could not list the Docker volumes") {
		t.Error(err)
	}
	g.set("away", "x")
	if _, err := g.ask("all"); err == nil || err.Error() != "Docker does not answer. Start Docker, then try again." {
		t.Error(err)
	}
}

// The page asks the server, and hears why there is no question.
func TestAskPruneOnTheServer(t *testing.T) {
	onSystem(t, "macOS")
	g := groupServer(t)
	get := func(scope string) (int, string) {
		req := httptest.NewRequest("GET", "/fragments/ask?what=prune&service="+scope, nil)
		req.Host = "127.0.0.1:55514"
		rec := httptest.NewRecorder()
		g.Handler().ServeHTTP(rec, req)
		return rec.Code, icons.ReplaceAllString(g.short.Replace(rec.Body.String()), "")
	}
	code, html := get("all")
	if code != 200 {
		t.Fatalf("%d %s", code, html)
	}
	lacks(t, "the question", html, `Remove all 4 environments and their data?</h2>`, `<p class="ask-warning"><span>One of them runs now, and stops first.</span></p>`,
		`<span class="ask-name">acme-web</span><span class="ask-what mono">fix/login</span><span class="ask-note ask-lost">3 volumes</span>`,
		`<span class="ask-name">Code</span><span class="ask-what">every folder and branch</span>`, `data-system="macOS" data-also="sf-search sf-login sf-up sf-gone">Remove 4 environments</button>`)
	// one that came since the last poll counts
	g.set("ps", g.runs("up", "login"))
	if _, html := get("stopped"); !strings.Contains(html, "Remove 2 stopped environments") {
		t.Error(html)
	}
	if code, text := get("none"); code != 409 || text != "service must be stopped, orphaned or all\n" {
		t.Errorf("%d %s", code, text)
	}
}

// An environment without volumes has no data to lose.
func TestAskPruneWithoutData(t *testing.T) {
	onSystem(t, "macOS")
	g := groupServer(t)
	g.set("volumes", "\n")
	g.set("mounts", "\n")
	v, err := g.ask("stopped")
	if err != nil || v.Title != "Remove 3 stopped environments?" || strings.Contains(words(v), "!") {
		t.Errorf("%v\n%s", err, words(v))
	}
	g.disk.contents = g.count()
	if v, _ := g.ask("stopped"); v.Hint != "Frees about 260 MB" {
		t.Errorf("their images go all the same: %q", v.Hint)
	}
}

// prune posts the action, and gives what the page hears: its lines, and the last object. also
// are the short names of the environments that the page showed.
func (g *group) prune(scope string, also ...string) (code int, lines string, last map[string]any) {
	g.t.Helper()
	projects := []string{}
	for _, name := range also {
		projects = append(projects, g.projects[name])
	}
	body, _ := json.Marshal(map[string]any{"action": "prune", "service": scope, "also": projects})
	return g.post(string(body))
}

func (g *group) post(body string) (code int, lines string, last map[string]any) {
	g.t.Helper()
	req := httptest.NewRequest("POST", "/api/actions", strings.NewReader(body))
	req.Host = "127.0.0.1:55514"
	req.Header.Set("X-Stackfork-Token", g.Token)
	req.Header.Set("Origin", "http://127.0.0.1:55514")
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, req)
	var said []string
	for _, l := range strings.Split(strings.TrimSpace(rec.Body.String()), "\n") {
		last = map[string]any{}
		if err := json.Unmarshal([]byte(g.short.Replace(l)), &last); err != nil {
			g.t.Fatalf("%v: %s", err, rec.Body)
		}
		if text, ok := last["line"]; ok {
			said = append(said, fmt.Sprint(text))
		} else if last["approved"] == true {
			said = append(said, "approved")
		}
	}
	return rec.Code, strings.Join(said, "\n"), last
}

// left are the environments that stackfork still knows.
func (g *group) left() string {
	var out []string
	for _, name := range []string{"up", "login", "search", "gone"} {
		if _, err := os.Stat(filepath.Join(g.NewStateBase, g.projects[name], "manifest.json")); err == nil {
			out = append(out, name)
		}
	}
	return strings.Join(out, " ")
}

// asksWith answers the native dialog with a function, and keeps its question.
func asksWith(t *testing.T, answer func() bool) (question *string) {
	t.Helper()
	old := Confirm
	t.Cleanup(func() { Confirm = old })
	question = new(string)
	Confirm = func(_, text string) (bool, error) { *question = text; return answer(), nil }
	return question
}

// The native dialog names the ones that the page showed, and only those go, one after the
// other. One that fails stays, and the others go all the same.
func TestPruneAGroup(t *testing.T) {
	g := groupServer(t)
	yes := false
	question := asksWith(t, func() bool { return yes })
	all := []string{"search", "login", "gone"}

	code, lines, last := g.prune("stopped", all...)
	if code != 200 || lines != "" || last["cancelled"] != true || last["message"] != "cancelled; nothing was changed" || g.asked() != "" || g.left() != "up login search gone" {
		t.Errorf("a no: %d %q %v", code, lines, last)
	}
	if want := "Remove 3 environments?\n\nacme-api / feat/search\nacme-web / fix/login\nold / spike\n\nThis deletes 4 Docker volumes. Their data is lost."; *question != want {
		t.Errorf("%q, want %q", *question, want)
	}

	yes = true
	g.disk.count.at, g.disk.frees = time.Now(), 0
	g.set("fail-sf-login", "Error response from daemon: volume is in use")
	code, lines, last = g.prune("stopped", all...)
	if code != 200 || lines != "approved\nacme-api / feat/search removed\nacme-web / fix/login was not removed: Error response from daemon: volume is in use\nold / spike removed" {
		t.Errorf("%d %s", code, lines)
	}
	if last["ok"] != false || last["message"] != "1 of 3 environments not removed. acme-web / fix/login: Error response from daemon: volume is in use" {
		t.Errorf("%v", last)
	}
	if got := g.asked(); got != "down sf-search, image rm sf-search-web:dev, down sf-login, down sf-gone, image rm sf-gone-web:dev" {
		t.Error(got)
	}
	if got := g.left(); got != "up login" {
		t.Error(got)
	}
	if !g.disk.count.at.IsZero() || g.disk.frees != 1 {
		t.Error("Disk has the sizes from before")
	}

	// it stays free for a second try, and one that the page showed and is gone is no trouble
	g.set("fail-sf-login", "")
	if _, _, last := g.prune("stopped", all...); last["ok"] != true || last["message"] != "removed 1 environment. 2 changed since the question, and were left alone" {
		t.Errorf("%v", last)
	}
	if *question != "Remove 1 environment?\n\nacme-web / fix/login\n\nThis deletes 3 Docker volumes. Their data is lost." {
		t.Errorf("%q", *question)
	}
	g.set("ps", g.runs("up"))
	if code, _, last := g.prune("stopped", all...); code != 409 || last["message"] != "they changed since the question. Nothing was removed" {
		t.Errorf("%d %v", code, last)
	}
	if got := g.left(); got != "up" {
		t.Error(got)
	}
}

// Nothing goes that a person did not see and agree to.
func TestPruneTakesOnlyWhatThePageShowed(t *testing.T) {
	g := groupServer(t)
	meanwhile := func() {}
	question := asksWith(t, func() bool { meanwhile(); return true })
	if code, _, last := g.post(`{"action": "prune", "service": "stopped"}`); code != 400 || last["message"] != "the page did not say which environments" {
		t.Errorf("a page that did not look: %d %v", code, last)
	}
	for what, c := range map[string]struct {
		scope   string
		also    []string
		message string
	}{
		"no group":             {"some", []string{"login"}, "service must be stopped, orphaned or all"},
		"one of another group": {"stopped", []string{"up"}, "they changed since the question. Nothing was removed"},
		"nobody":               {"all", nil, "they changed since the question. Nothing was removed"},
	} {
		if code, _, last := g.prune(c.scope, c.also...); code != 409 || last["message"] != c.message {
			t.Errorf("%s: %d %v", what, code, last)
		}
	}
	if *question != "" || g.asked() != "" {
		t.Fatalf("%q", *question)
	}

	// one that started after the last poll, one that is busy, and one that the page did not have
	if _, err := g.collect(); err != nil {
		t.Fatal(err)
	}
	g.set("ps", g.runs("up", "search"))
	g.tryLockProject(g.projects["login"])
	if _, lines, last := g.prune("stopped", "search", "login", "gone"); last["message"] != "removed 1 environment. 2 changed since the question, and were left alone" || lines != "approved\nold / spike removed" {
		t.Errorf("%q %v", lines, last)
	}
	if got := g.asked(); got != "down sf-gone, image rm sf-gone-web:dev" || *question != "Remove 1 environment?\n\nold / spike\n\nThis deletes 1 Docker volume. Its data is lost." {
		t.Errorf("%s: %q", got, *question)
	}
	if code, _, last := g.prune("all", "login", "up"); code != 200 || last["message"] != "removed 1 environment. One changed since the question, and was left alone" || g.left() != "login search" {
		t.Errorf("%d %v, left: %s", code, last, g.left())
	}
	g.asked()
	g.unlockProject(g.projects["login"])

	// while the window of the system is open, the group belongs to it, and a volume that comes
	// then is not one that a person agreed to
	g.set("ps", "\n")
	meanwhile = func() {
		if g.tryLockProject(g.projects["login"]) || g.tryLockProject(g.projects["search"]) {
			t.Error("somebody else can take it")
		}
		g.set("volumes", "sf-login\tsf-login_db\nsf-login\tsf-login_new\n")
	}
	_, lines, last := g.prune("stopped", "search", "login")
	if want := "1 of 2 environments not removed. acme-web / fix/login: more Docker volumes than you confirmed (sf-login_new)"; last["ok"] != false || last["message"] != want || !strings.HasPrefix(lines, "approved\nacme-api / feat/search removed\nacme-web / fix/login was not removed: more ") {
		t.Errorf("%q %v", lines, last)
	}
	if got := g.left(); got != "login" {
		t.Error(got)
	}
	meanwhile = func() {}
	g.set("bad-volumes", "x")
	*question = ""
	if _, lines, last := g.prune("stopped", "login"); last["ok"] != false || !strings.Contains(fmt.Sprint(last["message"]), "could not list the Docker volumes") || lines != "" || *question != "" {
		t.Errorf("nobody knows what goes: %q %v", lines, last)
	}
	g.set("bad-volumes", "")
	g.set("away", "x")
	if code, _, last := g.prune("stopped", "login"); code != 409 || last["message"] != "Docker does not answer. Start Docker, then try again." {
		t.Errorf("%d %v", code, last)
	}
}

// The list says what goes while it goes, and each one leaves it at once.
func TestPruneShowsWhereItIs(t *testing.T) {
	g := groupServer(t)
	asksWith(t, func() bool { return true })
	states := func() string {
		t.Helper()
		inv, err := g.collect()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, in := range inv.Instances {
			view := ""
			if word, ok := g.doing.Load(in.Project); ok {
				view = " " + word.(string)
			}
			out = append(out, g.short.Replace(in.Project)+view)
		}
		slices.Sort(out)
		return strings.Join(out, ", ")
	}
	g.set("hold-sf-search", "x")
	g.set("fail-sf-search", "it is in use")
	g.set("hold-sf-login", "x")
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.prune("stopped", "search", "login")
	}()
	begun(t, g.asked, "down sf-search")
	g.cache.stale()
	if got := states(); got != "sf-gone, sf-login Removing…, sf-search Removing…, sf-up" {
		t.Error(got)
	}
	g.set("hold-sf-search", "")
	begun(t, g.asked, "down sf-login")
	if got := states(); got != "sf-gone, sf-login Removing…, sf-search, sf-up" {
		t.Errorf("the first one stays: %s", got)
	}
	g.set("hold-sf-login", "")
	<-done
	if got := states(); got != "sf-gone, sf-search, sf-up" {
		t.Errorf("the second one is gone at once: %s", got)
	}
	if g.Running() != 0 {
		t.Error("a lock stays")
	}
}

// The last ones wait for minutes. What somebody starts in a terminal in that time stays, but
// not when a person asked for all of them.
func TestPruneLeavesWhatStartsMeanwhile(t *testing.T) {
	g := groupServer(t)
	asksWith(t, func() bool { return true })
	meanwhile := func(scope string, then func()) (lines string, last map[string]any) {
		t.Helper()
		g.set("hold-sf-search", "x")
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, lines, last = g.prune(scope, "search", "login")
		}()
		begun(t, g.asked, "down sf-search")
		then()
		g.set("hold-sf-search", "")
		<-done
		return lines, last
	}
	g.set("fail-sf-search", "it is in use")
	const started = "acme-web / fix/login was not removed: somebody started it since the question"
	lines, last := meanwhile("stopped", func() { g.set("started", "sf-login\tc2\n") })
	if !strings.HasSuffix(lines, "\n"+started) || !strings.HasSuffix(fmt.Sprint(last["message"]), "acme-web / fix/login: somebody started it since the question") || g.asked() != "" {
		t.Errorf("a container: %q %v", lines, last)
	}
	g.set("started", "")
	login, web := filepath.Join(g.NewStateBase, g.projects["login"]), aliveApp(t)
	lines, last = meanwhile("stopped", func() { withApps(t, login, map[string]state.HostProc{"web": web}) })
	if !strings.HasSuffix(lines, "\n"+started) || g.asked() != "" || g.left() != "up login search gone" {
		t.Errorf("a local app: %q %v", lines, last)
	}
	withApps(t, login, nil)
	g.set("started", "sf-login\tc2\n")
	if lines, last = meanwhile("all", func() {}); !strings.HasSuffix(lines, "\nacme-web / fix/login removed") || g.left() != "up search gone" {
		t.Errorf("everything: %q %v", lines, last)
	}
}

// A local app stops first. The question says that it runs, so that does not keep the
// environment. One that does not stop does: without the record nobody finds it again.
func TestPruneAnOrphanWithALocalApp(t *testing.T) {
	g := groupServer(t)
	asksWith(t, func() bool { return true })
	dir := filepath.Join(g.NewStateBase, g.projects["gone"])
	run := func(app state.HostProc) string {
		t.Helper()
		withApps(t, dir, map[string]state.HostProc{"web": app})
		if v, err := g.ask("orphaned"); err != nil || !slices.Equal(v.Warnings, []string{"It runs now, and stops first."}) {
			t.Errorf("%s %v", words(v), err)
		}
		_, _, last := g.prune("orphaned", "gone")
		return fmt.Sprint(last["message"])
	}
	stays := aliveApp(t) // in the process group of the test, so stackfork does not touch it
	if got := run(stays); got != "not removed. old / spike: the local app web did not stop, so the environment stays in the list" || g.left() != "up login search gone" {
		t.Errorf("%q, left: %s", got, g.left())
	}
	child := exec.Command("sleep", "60")
	child.SysProcAttr = state.DetachAttr()
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	go child.Wait()                            //nolint:errcheck // else it stays as a zombie
	t.Cleanup(func() { child.Process.Kill() }) //nolint:errcheck // it is ours
	start, err := state.ProcStart(child.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	app := state.HostProc{PID: child.Process.Pid, StartedAt: start, Cmdline: child.Args}
	if got := run(app); got != "removed 1 environment" || g.left() != "up login search" || state.HostAlive(app) || !state.HostAlive(stays) {
		t.Errorf("%q, left: %s", got, g.left())
	}
}

// The window of the system has no place for a long list.
func TestPruneText(t *testing.T) {
	var list []inventory.Instance
	volumes := map[string][]lifecycle.Volume{}
	for i := range 23 {
		in := inventory.Instance{Project: fmt.Sprintf("sf-%d", i), App: "acme-web", Branch: fmt.Sprintf("b%d", i)}
		list, volumes[in.Project] = append(list, in), []lifecycle.Volume{{Name: "x"}}
	}
	text := pruneText(list, volumes)
	if !strings.HasPrefix(text, "Remove 23 environments?\n\nacme-web / b0\nacme-web / b1\n") || !strings.HasSuffix(text, "\nacme-web / b19\nand 3 more\n\nThis deletes 23 Docker volumes. Their data is lost.") {
		t.Error(text)
	}
	if text := pruneText(list[:20], nil); !strings.HasSuffix(text, "\nacme-web / b19\n\nNo data is lost: there are no Docker volumes.") {
		t.Error(text)
	}
}
