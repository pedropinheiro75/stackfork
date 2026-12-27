package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// agentDef is a coding agent CLI that the set up (setup.go) can open in a
// terminal with the learn prompt as its first message.
type agentDef struct {
	ID, Name, Bin string
	Flag          string // before the prompt ("" = positional)
}

var learnAgents = []agentDef{
	{ID: "claude", Name: "Claude Code", Bin: "claude"},
	{ID: "codex", Name: "Codex", Bin: "codex"},
	{ID: "copilot", Name: "Copilot CLI", Bin: "copilot", Flag: "-i"},
}

// LookPath finds an agent's binary; a var so tests control what is
// "installed".
var LookPath = exec.LookPath

// agentChoice is an agent, and why it cannot open in a folder ("" = it can).
type agentChoice struct{ ID, Name, Reason string }

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// scannedRepo returns the repo the scan found at path, under a configured
// root, or nil.
func (s *Server) scannedRepo(path string) *repos.Repo {
	res, _ := s.currentRepos()
	for i := range res.Repos {
		if res.Repos[i].Path == path && inConfiguredRoots(path) {
			return &res.Repos[i]
		}
	}
	return nil
}

func agentChoices(cfg *config.Config, repo string) []agentChoice {
	var out []agentChoice
	for _, a := range learnAgents {
		c := agentChoice{ID: a.ID, Name: a.Name}
		if denied, reason := cfg.AgentDenied(a.ID, repo); denied {
			c.Reason = reason
		} else if _, err := LookPath(a.Bin); err != nil {
			c.Reason = "not installed on this machine"
		}
		out = append(out, c)
	}
	return out
}

// terminalApp picks the terminal: the "terminal" config key, else the one
// the dashboard was started from, else Terminal.app.
func terminalApp(cfg *config.Config) string {
	if t := cfg.Terminal(); t != "" {
		return t
	}
	switch os.Getenv("TERM_PROGRAM") {
	case "WarpTerminal":
		return "warp"
	case "iTerm.app":
		return "iterm"
	}
	return "terminal"
}

// terminalName is the name of a terminal on the screen.
func terminalName(term string) string {
	switch {
	case runtime.GOOS == "windows":
		return "PowerShell"
	case term == "warp":
		return "Warp"
	case term == "iterm":
		return "iTerm"
	case term == "terminal":
		return "Terminal"
	}
	return term
}

// handleLearn is POST /api/learn {repo, agent}: opens a terminal window in
// the repo running the agent with the learn prompt.
func (s *Server) handleLearn(w http.ResponseWriter, r *http.Request) {
	if !s.tokenValid(r) {
		http.Error(w, "missing or invalid token", http.StatusForbidden)
		return
	}
	if !s.originAllowed(r.Header.Get("Origin")) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	var req struct{ Repo, Agent string }
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	repo := s.scannedRepo(req.Repo)
	if repo == nil {
		writeActionResult(w, http.StatusForbidden, actionResponse{Message: "not a repo found by the scan under a configured folder"})
		return
	}
	cfg, err := config.Load()
	if err != nil {
		writeActionResult(w, http.StatusInternalServerError, actionResponse{Message: err.Error()})
		return
	}
	var agent *agentDef
	for i := range learnAgents {
		if learnAgents[i].ID == req.Agent {
			agent = &learnAgents[i]
		}
	}
	if agent == nil {
		writeActionResult(w, http.StatusBadRequest, actionResponse{Message: "unknown agent"})
		return
	}
	for _, c := range agentChoices(cfg, repo.Path) {
		if c.ID == agent.ID && c.Reason != "" {
			writeActionResult(w, http.StatusForbidden, actionResponse{Message: agent.Name + ": " + c.Reason})
			return
		}
	}
	term := terminalApp(cfg)
	if err := OpenAgentTerminal(s.NewStateBase, term, repo.Path, *agent, repos.Prompt(repo.Name, repo.Path, repo.DefaultBranch)); err != nil {
		writeActionResult(w, http.StatusOK, actionResponse{Message: terminalName(term) + " did not open: " + err.Error()})
		return
	}
	writeActionResult(w, http.StatusOK, actionResponse{OK: true, Message: fmt.Sprintf("opened %s in %s for %s", agent.Name, terminalName(term), repo.Name)})
}

// removeOldLaunchFiles removes the launch files in launchDir that are more
// than an hour old at now: a terminal needs them only for the second it takes
// to read them. launchDir is under a path that the person chose, and can have
// characters such as [ that mean something in a pattern, so it is listed and
// never matched. Only regular files go, not links or directories. A file that
// cannot be read or removed stays, and does not stop the launch.
func removeOldLaunchFiles(launchDir string, now time.Time) {
	entries, _ := os.ReadDir(launchDir) //nolint:errcheck // best effort
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "learn-") {
			continue
		}
		// Info does not follow a link.
		fi, err := e.Info()
		if err != nil || !fi.Mode().IsRegular() || now.Sub(fi.ModTime()) <= time.Hour {
			continue
		}
		_ = os.Remove(filepath.Join(launchDir, e.Name()))
	}
}

// OpenAgentTerminal writes a launch script (cd, run the agent with the
// prompt, then stay in a login shell) and opens it in the terminal. A var
// so tests do not open windows.
var OpenAgentTerminal = func(stateBase, term, dir string, a agentDef, prompt string) error {
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		return errors.New("opening a terminal is macOS and Windows only for now; copy the prompt instead")
	}
	launchDir := filepath.Join(stateBase, "agent-launch")
	if err := os.MkdirAll(launchDir, 0o700); err != nil {
		return err
	}
	removeOldLaunchFiles(launchDir, time.Now())
	id := fmt.Sprintf("learn-%d", time.Now().UnixNano())
	if runtime.GOOS == "windows" {
		return openWindowsTerminal(launchDir, id, dir, a, prompt)
	}
	cmd := a.Bin
	if a.Flag != "" {
		cmd += " " + a.Flag
	}
	script := fmt.Sprintf("#!/bin/zsh -l\ncd %s || exit 1\n%s %s\nexec /bin/zsh -l\n", shq(dir), cmd, shq(prompt))
	scriptPath := filepath.Join(launchDir, id+".command")
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil {
		return err
	}
	switch term {
	case "warp":
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		cfgDir := filepath.Join(home, ".warp", "launch_configurations")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			return err
		}
		// One file, overwritten each time: Warp lists every file here in
		// its launch menu.
		yaml := fmt.Sprintf("---\nname: stackfork-learn\nwindows:\n  - tabs:\n      - title: %q\n        layout:\n          cwd: %q\n          commands:\n            - exec: %q\n",
			"learn "+filepath.Base(dir)+" ("+a.Name+")", dir, scriptPath)
		if err := os.WriteFile(filepath.Join(cfgDir, "stackfork-learn.yaml"), []byte(yaml), 0o644); err != nil {
			return err
		}
		return openMac("warp://launch/stackfork-learn.yaml")
	case "iterm":
		return openMac("-a", "iTerm", scriptPath)
	case "terminal":
		return openMac("-a", "Terminal", scriptPath)
	}
	return fmt.Errorf("unknown terminal %q in the config; use warp, iterm or terminal", term)
}

// openMac opens an app. It says why it could not in the words of the system, such as "Unable
// to find application named 'iTerm'".
func openMac(args ...string) error {
	out, err := exec.Command("open", args...).CombinedOutput()
	if err != nil {
		return errors.New(lastLine(string(out), err))
	}
	return nil
}

// openWindowsTerminal writes the prompt and a .ps1 launcher next to each
// other (same 0o700 dir) and opens a PowerShell window running it: Windows
// Terminal when wt.exe is on PATH, else a plain PowerShell in its own console.
func openWindowsTerminal(launchDir, id, dir string, a agentDef, prompt string) error {
	promptPath := filepath.Join(launchDir, id+".prompt.txt")
	if err := os.WriteFile(promptPath, []byte(prompt), 0o600); err != nil {
		return err
	}
	ps1 := filepath.Join(launchDir, id+".ps1")
	if err := os.WriteFile(ps1, psLauncherFile(psLauncherScript(dir, a.Bin, a.Flag, promptPath)), 0o600); err != nil {
		return err
	}
	if wt, err := exec.LookPath("wt.exe"); err == nil && wtUsable(dir) && wtUsable(ps1) {
		return exec.Command(wt, "-d", dir, "powershell", "-NoExit", "-ExecutionPolicy", "Bypass", "-File", ps1).Start()
	}
	c := exec.Command("powershell", "-NoExit", "-ExecutionPolicy", "Bypass", "-File", ps1)
	c.SysProcAttr = newConsoleAttr()
	return c.Start()
}
