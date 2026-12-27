package dashboard

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// homeWith is the home of a person who has these folders. A name that ends in ! is a file.
func homeWith(t *testing.T, names ...string) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home) // os.UserHomeDir on Windows
	for _, name := range names {
		if file, ok := strings.CutSuffix(name, "!"); ok {
			err = os.WriteFile(filepath.Join(home, file), nil, 0o600)
		} else {
			err = os.MkdirAll(filepath.Join(home, name), 0o755)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return home
}

// Which step comes next, and what it is about.
func TestFirstRunOf(t *testing.T) {
	home := homeWith(t, "code", "Projects")
	at := time.Now()
	repo := func(name, readiness string, days int) repos.Repo {
		return repos.Repo{Name: name, Path: "/" + name, Readiness: readiness, LastCommit: at.AddDate(0, 0, -days)}
	}
	fresh, old, draft, ready := repo("fresh", repos.Unknown, 1), repo("old", repos.NeedsLearn, 9), repo("draft", repos.Draft, 5), repo("ready", repos.Ready, 30)
	code := []string{filepath.Join(home, "code")}
	for what, c := range map[string]struct {
		roots []string
		found *repos.Result
		want  string
	}{
		"nothing":                 {nil, nil, `1 [] "~/code" 0/0 ""`},
		"nothing, after a scan":   {nil, &repos.Result{}, `1 [] "~/code" 0/0 ""`},
		"nobody looked yet":       {code, nil, `1 [~/code] "" 0/0 "" looking`},
		"a folder without any":    {code, &repos.Result{}, `1 [~/code] "~/Projects" 0/0 ""`},
		"none has a set up":       {code, &repos.Result{Repos: []repos.Repo{old, fresh}}, `2 [~/code] "" 0/2 "fresh"`},
		"somebody began with one": {code, &repos.Result{Repos: []repos.Repo{old, draft, fresh}}, `2 [~/code] "" 0/3 "draft" draft`},
		"one is ready":            {append(code, "/elsewhere"), &repos.Result{Repos: []repos.Repo{old, draft, fresh, ready}}, `3 [~/code /elsewhere] "" 1/4 "ready"`},
		"two are":                 {code, &repos.Result{Repos: []repos.Repo{old, ready, repo("newer", repos.Ready, 20)}}, `3 [~/code] "" 2/3 "newer"`},
	} {
		cfg := &config.Config{Roots: c.roots}
		f := firstRunOf(cfg, cfg.ResolvedRoots(), c.found)
		got := fmt.Sprintf("%d %v %q %d/%d %q", f.Step, f.Folders, f.Likely, f.Ready, f.Repos, f.Next.Name)
		if f.Looking {
			got += " looking"
		}
		if f.Draft() {
			got += " draft"
		}
		if got != c.want {
			t.Errorf("%s: %s, want %s", what, got, c.want)
		}
	}
}

// The field begins with a folder that is there and that can be added: the names have an order,
// and nobody looks in the folder.
func TestLikelyFolder(t *testing.T) {
	for _, c := range []struct{ there, set, want string }{
		{"", "", ""},
		{"Desktop Music notes", "", ""},
		{"src Work Music", "", "~/Work"},
		{"DEV Projects Developer", "", "~/Projects"},
		{"code! work", "", "~/work"},
		{"code work", "code", "~/work"},
		{"code/acme work/acme", "code/acme", "~/work"}, // it would hold a folder that is set
		{"code", "code", ""},
	} {
		home := homeWith(t, strings.Fields(c.there)...)
		cfg := &config.Config{}
		if c.set != "" {
			cfg.Roots = []string{filepath.Join(home, c.set)}
		}
		if got := likelyFolder(cfg); got != c.want {
			t.Errorf("%q with %q set: %q, want %q", c.there, c.set, got, c.want)
		}
	}
	home := homeWith(t, "elsewhere")
	if err := os.Symlink(filepath.Join(home, "elsewhere"), filepath.Join(home, "code")); err == nil {
		if got := likelyFolder(&config.Config{}); got != "" {
			t.Errorf("a link: %q", got)
		}
	}
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	if got := likelyFolder(&config.Config{}); got != "" {
		t.Errorf("no home: %q", got)
	}
}

// What the page says at each step. The one that is next is the current step and has the filled
// button. One that waits has a hollow node, and one that is done says so.
func TestFirstRunMarkup(t *testing.T) {
	step := regexp.MustCompile(`<li class="first-step( node-sleep)?"( aria-current="step")?>`)
	folder := `<span class="mono">~/&lt;code&gt;</span>`
	form := `<form class="set-add" data-first-folder><input type="text" name="value" class="mono" value="~/&lt;src&gt;"`
	change := `data-goto="settings" data-key="first/folders" aria-label="Change the folders">Change</button>`
	next := repos.Repo{Name: "<web>", Path: `/a "b"`}
	for what, c := range map[string]struct {
		f         firstRun
		steps     string // now, waits or done
		want, not []string
	}{
		"nothing":            {firstRun{Step: 1, Likely: "~/<src>"}, "now waits waits", []string{"stackfork looks for Git repositories in it and lists their branches.", form, `aria-label="Folder that holds your code" data-key="first/folder"`, `required><button type="submit" class="btn btn-primary" data-key="first/add">Add folder</button></form><p class="form-error" role="alert"></p>`}, []string{"Change", "Done: ", "first-do", "Looking"}},
		"looking":            {firstRun{Step: 1, Folders: []string{"~/<code>"}, Looking: true}, "now waits waits", []string{`<p role="status" class="first-wait" tabindex="-1" data-key="first/wait">`, "Looking for repositories in " + folder + "&hellip;"}, []string{"<form", "btn-primary"}},
		"no repository":      {firstRun{Step: 1, Folders: []string{"~/<code>", "/b"}, Likely: "~/<src>"}, "now waits waits", []string{"No Git repository in " + folder + " and 1 more folder<button", change, form}, []string{"stackfork looks"}},
		"one, no set up":     {firstRun{Step: 2, Folders: []string{"~/<code>"}, Repos: 1, Next: next}, "done now waits", []string{`<span class="sr-only">Done: </span>Pick the folder`, "1 repository in " + folder + "<button", change, "Claude Code, Codex or Copilot CLI reads it once and saves how it starts.", `class="btn btn-primary" data-setup="/a &#34;b&#34;" data-key="first/setup"><span>Set up &lt;web&gt;</span></button></p>`}, []string{"<form", "Show all", "data-start-branch"}},
		"many, no set up":    {firstRun{Step: 2, Folders: []string{"~/<code>", "/b", "/c"}, Repos: 12, Next: next}, "done now waits", []string{"12 repositories in " + folder + " and 2 more folders<button", `data-goto="repos" data-repos-all data-key="first/repos">Show all 12</button>`}, []string{"began"}},
		"one that began":     {firstRun{Step: 2, Folders: []string{"~/<code>"}, Repos: 2, Next: repos.Repo{Name: "<web>", Readiness: repos.Draft}}, "done now waits", []string{"The set up of &lt;web&gt; began, and nobody verified it yet."}, []string{"reads it once"}},
		"one is ready":       {firstRun{Step: 3, Folders: []string{"~/<code>"}, Repos: 3, Ready: 1, Next: next}, "done done now", []string{`<span class="sr-only">Done: </span>Set up a project`, "&lt;web&gt; is ready<button", `data-goto="repos" data-repos-all data-key="first/another">Set up another</button>`, `class="btn btn-primary" data-start-branch data-key="first/start">Start a branch</button>`}, []string{"<form", "data-setup", "reads it once"}},
		"some are ready":     {firstRun{Step: 3, Folders: []string{"~/<code>"}, Repos: 3, Ready: 2, Next: next}, "done done now", []string{"2 of 3 repositories are ready<button"}, []string{"is ready"}},
		"everything has one": {firstRun{Step: 3, Folders: []string{"~/<code>"}, Repos: 1, Ready: 1, Next: next}, "done done now", []string{"&lt;web&gt; is ready</p>"}, []string{"Set up another"}},
	} {
		var b bytes.Buffer
		if err := indexTemplate.ExecuteTemplate(&b, "first-run", c.f); err != nil {
			t.Fatal(err)
		}
		html := icons.ReplaceAllString(b.String(), "")
		var steps []string
		for i, m := range step.FindAllStringSubmatch(html, -1) {
			steps = append(steps, map[string]string{" node-sleep": "waits", " aria-current=\"step\"": "now", "": "done"}[m[1]+m[2]])
			of := strings.Split(html, "<li ")[i+1]
			if lines, checks := strings.Count(of, `<svg class="fork"`), strings.Count(of, "fork-check"); lines != 1 || checks != map[string]int{"done": 1}[steps[i]] {
				t.Errorf("%s: step %d has %d lines and %d checks", what, i+1, lines, checks)
			}
		}
		if got := strings.Join(steps, " "); got != c.steps {
			t.Errorf("%s: %s, want %s", what, got, c.steps)
		}
		lacks(t, what, html, append(c.want, `<div class="empty first" id="tree-empty">`, "<h2>Run every branch at once</h2>", `<ol class="first-steps" role="list">`)...)
		for _, n := range c.not {
			if strings.Contains(html, n) {
				t.Errorf("%s: %q in\n%s", what, n, html)
			}
		}
		if n := strings.Count(html, "btn-primary"); n > 1 {
			t.Errorf("%s: %d filled buttons", what, n)
		}
	}
}

// The page never waits for a scan. It takes the last one when that is about the folders that are
// set now, and begins another one when it is old.
func TestFoundIn(t *testing.T) {
	home := homeWith(t, "code", "work")
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	s, err := New(t.TempDir(), t.TempDir(), "test", 55515)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	set := func(names ...string) (roots []string) {
		for _, n := range names {
			roots = append(roots, filepath.Join(home, n))
		}
		return roots
	}
	s.repos.scanning = true // one is on its way, and does not end
	if s.foundIn(set("code")) != nil {
		t.Error("nobody looked yet")
	}
	res := &repos.Result{Roots: []repos.RootInfo{{Path: filepath.Join(home, "code"), Repos: 1}}, Repos: []repos.Repo{{Name: "web"}}}
	s.repos.res, s.repos.at = res, time.Now()
	if got := s.foundIn(set("code")); got != res {
		t.Errorf("%+v", got)
	}
	for _, other := range [][]string{set("work"), set("code", "work"), set()} {
		if s.foundIn(other) != nil {
			t.Errorf("it is about another folder: %v", other)
		}
	}
	s.repos.scanning, s.repos.asked, s.repos.seen = false, 1, 0 // an action ended: the folders are the same
	if s.foundIn(set("code")) != res || s.repos.scanning {
		t.Error("the last one is some milliseconds old")
	}
	s.repos.seen, s.repos.at = 1, time.Now().Add(-time.Minute)
	if s.foundIn(set("code")) != res {
		t.Error("the old one stays until the next one is there")
	}
	s.Wait()
	if s.repos.res == res {
		t.Error("nobody asked for a new one")
	}
}

// The steps show only while there is no environment, and a config file that nobody can read does
// not take the page away.
func TestFirstRunOnThePage(t *testing.T) {
	homeWith(t, "code")
	dir := t.TempDir()
	t.Setenv("STACKFORK_CONFIG_DIR", dir)
	s, err := New(t.TempDir(), t.TempDir(), "test", 55516)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	up := inventory.DockerStatus{Reachable: true}
	if f := s.page(inventory.Inventory{Docker: up}).First; f.Step != 1 || f.Likely != "~/code" {
		t.Errorf("%+v", f)
	}
	one := []inventory.Instance{inst("acme", "sf-1", "main", "running", true, time.Now())}
	if f := s.page(inventory.Inventory{Docker: up, Instances: one}).First; f.Step != 0 {
		t.Errorf("there is an environment: %+v", f)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p := s.page(inventory.Inventory{Docker: up}); p.First.Step != 1 || !p.Resume {
		t.Errorf("%+v", p.First)
	}
	s.Wait()
}

// Repositories asks for the first folder too. While the first look in it takes its time, the
// page says so, and does not offer the next one.
func TestRepositoriesWhileItLooks(t *testing.T) {
	home := homeWith(t, "code", "Projects")
	dir := t.TempDir()
	t.Setenv("STACKFORK_CONFIG_DIR", dir)
	s, err := New(t.TempDir(), t.TempDir(), "test", 55517)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.repos.res, s.repos.at, s.repos.scanning = &repos.Result{Roots: []repos.RootInfo{}}, time.Now(), true // of before the folder, and the next one does not end
	list := func(roots ...string) string {
		t.Helper()
		cfg := &config.Config{Roots: roots}
		if err := cfg.Save(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("GET", "/fragments/repos", nil)
		req.Host = "127.0.0.1:55517"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		return icons.ReplaceAllString(rec.Body.String(), "")
	}
	lacks(t, "no folder", list(), `id="repos-first"`, `data-first-folder><input type="text" name="value" class="mono" value="~/code"`)
	code, projects := filepath.Join(home, "code"), filepath.Join(home, "Projects")
	if got := list(code, projects); !strings.Contains(got, `data-key="first/wait">Looking for repositories in <span class="mono">~/code</span> and 1 more folder&hellip;</p>`) || strings.Contains(got, "<form") || strings.Contains(got, "No repository in") {
		t.Errorf("it looks:\n%s", got)
	}
	s.repos.res = &repos.Result{Configured: true, Roots: []repos.RootInfo{{Path: code}}}
	if got := list(code); !strings.Contains(got, "No repository in your folders") || strings.Contains(got, "Looking") {
		t.Errorf("it looked, and found nothing:\n%s", got)
	}
	s.repos.res = &repos.Result{Configured: true, Roots: []repos.RootInfo{{Path: code}}, Repos: []repos.Repo{{Name: "web", Path: code + "/web"}}}
	if got := list(code, projects); !strings.Contains(got, `data-name="web"`) || strings.Contains(got, "Looking") {
		t.Errorf("what it knows stays while it looks in one more:\n%s", got)
	}
}
