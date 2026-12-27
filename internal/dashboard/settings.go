package dashboard

import (
	"bytes"
	"net/http"
	"os"
	"slices"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// Settings has a row for each thing that a person decides for this machine. The server
// writes what is set now, in parts (GET /fragments/settings), as in the other views. The
// fields that a person types in are no part of that: a poll never writes over them.

// settingsPage is the view.
type settingsPage struct {
	File      string // the configuration
	Folders   []scannedFolder
	Skip      []string
	Depths    []depthOption
	Resume    bool
	Addresses []addressOption
	Secrets   []secretView
}

func (s *Server) handleSettingsFragment(w http.ResponseWriter, r *http.Request) {
	res, _ := s.currentRepos()
	file, _ := config.Path()
	cfg, err := config.Load()
	if err != nil {
		cfg = &config.Config{}
	}
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "settings-parts", settingsPage{File: file, Folders: foldersOf(cfg, res), Skip: cfg.Exclude, Depths: depthOptions(cfg.Depth()),
		Resume: cfg.ResumeEnabled(), Addresses: addressOptions(cfg), Secrets: s.secretMappings(cfg)}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b.Bytes()) //nolint:errcheck // client gone
}

// scannedFolder is one that a person chose.
type scannedFolder struct {
	Path  string
	Repos int  // that the last scan found, or -1 when it did not look there yet
	Gone  bool // it is not on the disk
}

func foldersOf(cfg *config.Config, res repos.Result) []scannedFolder {
	var out []scannedFolder
	for _, root := range cfg.ResolvedRoots() {
		f := scannedFolder{Path: root, Repos: -1}
		if i := slices.IndexFunc(res.Roots, func(r repos.RootInfo) bool { return r.Path == root }); i >= 0 {
			f.Repos = res.Roots[i].Repos
		}
		_, err := os.Stat(root)
		f.Gone = os.IsNotExist(err)
		out = append(out, f)
	}
	return out
}

// depthOption is one entry of "Levels deep".
type depthOption struct {
	N        int
	Selected bool
}

// maxDepth is the deepest that the configuration takes (config.SetMaxDepth).
const maxDepth = 12

func depthOptions(now int) []depthOption {
	out := make([]depthOption, maxDepth)
	for i := range out {
		out[i] = depthOption{i + 1, i+1 == now}
	}
	if now > maxDepth { // somebody wrote it in the file
		out = append(out, depthOption{now, true})
	}
	return out
}

// addressOption is one way to name a new environment in the browser.
type addressOption struct {
	Value, Text, Example string
	Selected             bool
}

// addressPresets are the ones that the page offers, the default first.
var addressPresets = []struct{ Template, Label string }{
	{identity.DefaultHostnameTemplate, "App and worktree"},
	{"{app}-{worktree}-{hash}", "App, worktree and a random end"},
	{"stackfork-{app}-{worktree}", "stackfork, app and worktree"},
	{"{worktree}", "Worktree"},
	{"{worktree}-{hash}", "Worktree and a random end"},
}

// addressOptions has an example of each, for the worktree feature-invoices of acme-web. A
// pattern that somebody wrote in the file is the last one.
func addressOptions(cfg *config.Config) []addressOption {
	now, known := cfg.HostnameTemplate(), false
	option := func(pattern, text string) addressOption {
		return addressOption{pattern, text, identity.RenderHostname(pattern, "acme-web", "feature-invoices", "977bbb347841"), pattern == now}
	}
	var out []addressOption
	for _, p := range addressPresets {
		known = known || p.Template == now
		out = append(out, option(p.Template, p.Label))
	}
	if !known {
		out = append(out, option(now, now))
	}
	return out
}

// Example is what the chosen pattern gives.
func (p settingsPage) Example() string {
	for _, a := range p.Addresses {
		if a.Selected {
			return a.Example
		}
	}
	return ""
}
