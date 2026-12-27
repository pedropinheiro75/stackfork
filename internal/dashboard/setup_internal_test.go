package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// agentsHere is a machine that has some agents, and two folders in Settings: client/, where a
// rule keeps claude away from the repository in it, and mine/app, which is a repository itself.
func agentsHere(t *testing.T, installed ...string) (cfg *config.Config, client, mine string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client, mine = filepath.Join(dir, "client", "app"), filepath.Join(dir, "mine", "app")
	for _, d := range []string{client, mine} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "init", "-q", "-b", "main", d).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	t.Setenv("STACKFORK_CONFIG_DIR", dir)
	t.Setenv("TERM_PROGRAM", "")
	b, err := json.Marshal(map[string]any{"roots": []string{filepath.Dir(client), mine}, "agentRules": []map[string]any{{"path": filepath.Dir(client), "deny": []string{"claude"}, "reason": "client policy"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	old := LookPath
	t.Cleanup(func() { LookPath = old })
	LookPath = func(bin string) (string, error) {
		for _, name := range installed {
			if name == bin {
				return "/bin/" + bin, nil
			}
		}
		return "", errors.New("missing")
	}
	if cfg, err = config.Load(); err != nil {
		t.Fatal(err)
	}
	return cfg, client, mine
}

// Each agent says what happens: it opens, it is not here, or a rule keeps it away from the
// folder. The first one that can open is chosen.
func TestSetupOf(t *testing.T) {
	opens := "Opens in a new " + terminalName("terminal") + " window, in the repository"
	for what, c := range map[string]struct {
		system, installed string
		client            bool
		want              string
	}{
		"two are here":              {"macOS", "claude codex", false, "claude* " + opens + "|codex " + opens + "|copilot off not installed on this machine|opens"},
		"a rule":                    {"macOS", "claude codex", true, "claude off client policy|codex* " + opens + "|copilot off not installed on this machine|opens"},
		"none can":                  {"macOS", "claude", true, "claude off client policy|codex off not installed on this machine|copilot off not installed on this machine|"},
		"a system without a window": {"", "codex", false, "claude off not installed on this machine|codex off Runs here. Open it yourself, and paste the prompt|copilot off not installed on this machine|"},
	} {
		onSystem(t, c.system)
		cfg, client, repo := agentsHere(t, strings.Fields(c.installed)...)
		if c.client {
			repo = client
		}
		v := setupOf(repos.Repo{Name: "app", Path: repo, DefaultBranch: "main", Readiness: repos.NeedsLearn}, cfg)
		var got string
		for _, a := range v.Agents {
			got += a.ID + map[bool]string{true: "*"}[a.Chosen] + map[bool]string{true: " off"}[a.Off] + " " + a.Note + "|"
		}
		if v.Opens {
			got += "opens"
		}
		if got != c.want || v.Ready || v.Name != "app" || !strings.HasPrefix(v.Prompt, "Using stackfork, run `stackfork learn` for `app` (`"+repo+"`) on branch `main` ") {
			t.Errorf("%s:\n%s\nwant\n%s\n%+v", what, got, c.want, v)
		}
	}
	if v := setupOf(repos.Repo{Readiness: repos.Ready}, &config.Config{}); !v.Ready {
		t.Error("it has a setup")
	}
}

// The dialog has the ids that setup.js knows, and escapes what comes from outside.
func TestSetupMarkup(t *testing.T) {
	html := func(v setupView) string {
		t.Helper()
		var b bytes.Buffer
		if err := indexTemplate.ExecuteTemplate(&b, "setup", v); err != nil {
			t.Fatal(err)
		}
		return icons.ReplaceAllString(b.String(), "")
	}
	v := setupView{Name: "<a>", Prompt: "run `x` for <a>\n  \"now\"", Opens: true, Agents: []setupAgent{{ID: "claude", Name: "Claude Code", Note: "client <policy>", Off: true}, {ID: "codex", Name: "Codex", Note: "opens", Chosen: true}}}
	got := html(v)
	lacks(t, "the dialog", got, `data-setup-cancel aria-label="Close"`, `<section aria-labelledby="setup-checks"><h3 id="setup-checks"`, `<h2 id="setup-title">Set up &lt;a&gt; with your agent</h2><p id="setup-text">Your agent reads the project once and saves how it starts, for you, your team and every other agent.</p>`,
		`<div class="agents" role="radiogroup" aria-label="Agent">`, `<label class="agent"><input type="radio" name="agent" value="claude" data-name="Claude Code" disabled data-off aria-describedby="agent-claude"><span class="agent-name">Claude Code</span><span id="agent-claude" class="agent-note">client &lt;policy&gt;</span></label>`,
		`<input type="radio" name="agent" value="codex" data-name="Codex" checked aria-describedby="agent-codex">`, `<ol class="setup-checks"><li>Starts it</li><li>Migrates</li><li>Seeds once</li><li>Signs in</li></ol>`,
		"<summary>Prompt it will run</summary><pre id=\"setup-prompt\" class=\"mono-log\" tabindex=\"0\">run `x` for &lt;a&gt;\n  &#34;now&#34;</pre>", `id="setup-copy" class="btn btn-small btn-ghost" data-copy="run `,
		`<p id="setup-status" role="status">Saved in <code>.stackfork</code>, inside the repository</p><p id="setup-error" class="form-error" role="alert"></p>`, `<button type="submit" id="setup-do" class="btn btn-primary">Start setup</button>`)
	if strings.Count(got, `id="setup-copy"`) != 1 {
		t.Errorf("one button that copies:\n%s", got)
	}
	v.Ready = true
	lacks(t, "one that has a setup", html(v), "Verify &lt;a&gt; with your agent</h2>", "reads the project again and saves what changed in how it starts, for you,")
	v.Opens = false
	got = html(v)
	lacks(t, "no agent can open", got, "Paste the prompt in your agent</p>", `id="setup-copy" class="btn btn-primary" data-copy="run `)
	if strings.Contains(got, "setup-do") || strings.Count(got, `id="setup-copy"`) != 1 {
		t.Errorf("there is nothing to start:\n%s", got)
	}

	// every place that sets up opens it with the path of the repository, and the page has it
	var b bytes.Buffer
	if err := indexTemplate.Execute(&b, pageView{}); err != nil {
		t.Fatal(err)
	}
	lacks(t, "the page", b.String(), `<dialog id="setup" class="modal ask setup" aria-labelledby="setup-title" aria-describedby="setup-text" tabindex="-1"></dialog>`, `<script src="/static/setup.js"></script>`)
	if strings.Contains(b.String(), "learn-modal") {
		t.Error("the page still has the old dialog")
	}
}

// The page asks the server for the dialog, and the click opens a window with the agent. What
// comes back says which one, or why not.
func TestSetupOnTheServer(t *testing.T) {
	onSystem(t, "macOS")
	_, client, mine := agentsHere(t, "claude", "codex")
	s, err := New(t.TempDir(), t.TempDir(), "test", 55514)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.currentRepos()
	s.Wait()
	get := func(repo string) (int, string) {
		req := httptest.NewRequest("GET", "/fragments/setup?repo="+url.QueryEscape(repo), nil)
		req.Host = "127.0.0.1:55514"
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code == 200 && rec.Header().Get("Cache-Control") != "no-store" {
			t.Error("the browser keeps it")
		}
		return rec.Code, rec.Body.String()
	}
	if code, body := get(mine); code != 200 || !strings.Contains(body, "Set up app with your agent") || !strings.Contains(body, `value="claude" data-name="Claude Code" checked`) {
		t.Errorf("%d %s", code, body)
	}
	if code, body := get("/gone"); code != 404 || !strings.HasPrefix(body, "This repository is not in the folders that stackfork scans.") {
		t.Errorf("%d %s", code, body)
	}

	var opened []string
	var fails error
	old := OpenAgentTerminal
	t.Cleanup(func() { OpenAgentTerminal = old })
	OpenAgentTerminal = func(_, term, dir string, a agentDef, prompt string) error {
		opened = append(opened, strings.Join([]string{term, dir, a.ID, prompt[:15]}, " "))
		return fails
	}
	window := terminalName("terminal")
	for _, c := range []struct {
		repo, agent string
		fails       error
		code        int
		want        string
		opened      string
	}{
		{mine, "codex", nil, 200, `true opened Codex in ` + window + ` for app`, "terminal " + mine + " codex Using stackfork"},
		{mine, "codex", errors.New("no such app"), 200, `false ` + window + ` did not open: no such app`, "terminal " + mine + " codex Using stackfork"},
		{client, "claude", nil, 403, "false Claude Code: client policy", ""},
		{mine, "copilot", nil, 403, "false Copilot CLI: not installed on this machine", ""},
		{mine, "other", nil, 400, "false unknown agent", ""},
		{"/gone", "codex", nil, 403, "false not a repo found by the scan under a configured folder", ""},
	} {
		opened, fails = nil, c.fails
		body, _ := json.Marshal(map[string]string{"repo": c.repo, "agent": c.agent})
		req := httptest.NewRequest("POST", "/api/learn", bytes.NewReader(body))
		req.Host = "127.0.0.1:55514"
		req.Header.Set("X-Stackfork-Token", s.Token)
		req.Header.Set("Origin", "http://127.0.0.1:55514")
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		var got struct {
			OK      bool
			Message string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("%v %s", err, rec.Body)
		}
		if said := map[bool]string{true: "true ", false: "false "}[got.OK] + got.Message; rec.Code != c.code || said != c.want || strings.Join(opened, "|") != c.opened {
			t.Errorf("%s in %s: %d %q %q", c.agent, c.repo, rec.Code, said, opened)
		}
	}
}

// The window runs a script: it goes to the repository, starts the agent with the prompt and
// leaves a shell. When no window opens the words of the system say why. The only open that this
// test can find is its own one.
func TestOpenAgentTerminal(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the terminals of macOS")
	}
	bin, home := t.TempDir(), t.TempDir()
	t.Setenv("PATH", bin)
	t.Setenv("HOME", home)
	open := func(term, does string) (asked, script string, err error) {
		t.Helper()
		state, log := t.TempDir(), filepath.Join(t.TempDir(), "asked")
		if err := os.WriteFile(filepath.Join(bin, "open"), []byte("#!/bin/sh\nprintf '%s ' \"$@\" > '"+log+"'\n"+does+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		err = OpenAgentTerminal(state, term, "/src/it's", agentDef{Name: "Codex", Bin: "codex", Flag: "-i"}, "run `x`, don't ask")
		b, _ := os.ReadFile(log)
		made, _ := filepath.Glob(filepath.Join(state, "agent-launch", "learn-*.command"))
		if len(made) != 1 {
			t.Fatalf("%s: one script, not %v", term, made)
		}
		code, _ := os.ReadFile(made[0])
		return strings.ReplaceAll(string(b), made[0], "SCRIPT"), string(code), err
	}
	const script = "#!/bin/zsh -l\ncd '/src/it'\\''s' || exit 1\ncodex -i 'run `x`, don'\\''t ask'\nexec /bin/zsh -l\n"
	for term, want := range map[string]struct{ name, asks string }{
		"terminal": {"Terminal", "-a Terminal SCRIPT "}, "iterm": {"iTerm", "-a iTerm SCRIPT "}, "warp": {"Warp", "warp://launch/stackfork-learn.yaml "},
	} {
		asked, got, err := open(term, "exit 0")
		if err != nil || asked != want.asks || got != script || terminalName(term) != want.name {
			t.Errorf("%s (%s): %v, open got %q, the script is\n%s", term, terminalName(term), err, asked, got)
		}
		if _, _, err := open(term, "echo opening; echo 'Unable to find application' >&2; exit 1"); err == nil || err.Error() != "Unable to find application" {
			t.Errorf("%s: %v", term, err)
		}
		if _, _, err := open(term, "exit 3"); err == nil || err.Error() != "exit status 3" {
			t.Errorf("%s says nothing: %v", term, err)
		}
	}
	warp, err := os.ReadFile(filepath.Join(home, ".warp", "launch_configurations", "stackfork-learn.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	lacks(t, "the window of Warp", string(warp), `title: "learn it's (Codex)"`, `cwd: "/src/it's"`, `exec: "`, `.command"`)
	if asked, _, err := open("kitty", "exit 0"); asked != "" || err == nil || err.Error() != `unknown terminal "kitty" in the config; use warp, iterm or terminal` || terminalName("kitty") != "kitty" {
		t.Errorf("another one: %v, open got %q", err, asked)
	}
}
