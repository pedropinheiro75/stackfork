package dashboard

import (
	"bytes"
	"net/http"
	"slices"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// setupView is the dialog that hands a repository to a coding agent (setup.js): the agents of
// this machine, and the prompt that the one of them that a person picks will run.
type setupView struct {
	Name   string
	Path   string
	Ready  bool // it has a setup already, and the agent checks it
	Agents []setupAgent
	Prompt string
	Opens  bool // one of them can open here. Without that a person takes the prompt along
}

type setupAgent struct {
	ID, Name, Note string
	Off, Chosen    bool
}

// handleSetup serves GET /fragments/setup?repo=PATH.
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	repo := s.scannedRepo(r.URL.Query().Get("repo"))
	if repo == nil {
		http.Error(w, "This repository is not in the folders that stackfork scans. Add its folder in Settings.", http.StatusNotFound)
		return
	}
	cfg, err := config.Load()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "setup", setupOf(*repo, cfg)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b.Bytes()) //nolint:errcheck // client gone
}

func setupOf(repo repos.Repo, cfg *config.Config) setupView {
	v := setupView{Name: repo.Name, Path: repo.Path, Ready: repo.Readiness == repos.Ready, Prompt: repos.Prompt(repo.Name, repo.Path, repo.DefaultBranch)}
	for _, c := range agentChoices(cfg, repo.Path) {
		a := setupAgent{ID: c.ID, Name: c.Name, Note: "Opens in a new " + terminalName(terminalApp(cfg)) + " window, in the repository", Off: c.Reason != ""}
		if a.Off {
			a.Note = c.Reason
		} else if askSystem() == "" { // only macOS and Windows can open a window
			a.Note, a.Off = "Runs here. Open it yourself, and paste the prompt", true
		}
		v.Agents = append(v.Agents, a)
	}
	if at := slices.IndexFunc(v.Agents, func(a setupAgent) bool { return !a.Off }); at >= 0 {
		v.Agents[at].Chosen, v.Opens = true, true
	}
	return v
}
