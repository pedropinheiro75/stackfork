package dashboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/runs"
)

// envRequest is POST /api/env's body (add-env-overrides D7): what to set and to
// unset in each service.
type envRequest struct {
	Project  string                         `json:"project"`
	Services map[string]lifecycle.EnvChange `json:"services"`
}

// handleEnvGet is the read model of the Variables tab: names, origins and
// the values of names that are not secret-like or vault references. A masked
// value is null in lifecycle.EnvView, so it never reaches the page.
func (s *Server) handleEnvGet(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project")
	instanceDir, _, _, _, err := s.resolveInstance(project)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	view, err := lifecycle.EnvView(instanceDir)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"project": project, "services": view}) //nolint:errcheck // response already committed
}

// handleEnvPost stores overrides, for every service or for none, and applies the
// services that changed as one run (D7). The same token and Origin checks as the
// other POSTs; a secret-like name is refused here, with no way to allow it (D5).
func (s *Server) handleEnvPost(w http.ResponseWriter, r *http.Request) {
	if !s.tokenValid(r) {
		http.Error(w, "missing or invalid token", http.StatusForbidden)
		return
	}
	if !s.originAllowed(r.Header.Get("Origin")) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	var req envRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	bad := func(msg string) { writeActionResult(w, http.StatusBadRequest, actionResponse{Message: msg}) }
	instanceDir, root, branch, _, err := s.resolveInstance(req.Project)
	if err != nil {
		bad(err.Error())
		return
	}
	services := slices.Sorted(maps.Keys(req.Services))
	if len(services) == 0 {
		bad("nothing to change")
		return
	}
	for _, service := range services {
		if c := req.Services[service]; len(c.Set) == 0 && len(c.Unset) == 0 {
			bad("nothing to change in " + service)
			return
		}
	}

	busy := func() {
		writeActionResult(w, http.StatusConflict, actionResponse{Message: "This environment is busy with another action. Save again when it ends."})
	}
	if !s.tryLockProject(req.Project) {
		busy()
		return
	}
	defer s.unlockProject(req.Project)
	// An up (or any run) owns the instance; the CLI waits, the page does not (D9). The
	// lock is taken before anything is stored, and it goes with the run of this save.
	held, err := runs.Hold(instanceDir)
	if errors.Is(err, runs.ErrBusy) {
		busy()
		return
	}
	if err != nil {
		bad(err.Error())
		return
	}
	if err := lifecycle.ChangeEnvOverrides(instanceDir, req.Services, false); err != nil {
		held.Release()
		var secret lifecycle.SecretNameError
		if errors.As(err, &secret) {
			bad(secret.Name + " looks like a secret. Map it under Settings → Secrets and let the service read the reference.")
			return
		}
		bad(err.Error())
		return
	}

	var out bytes.Buffer
	run, outcomes, code, err := lifecycle.ApplyEnvHeld(held, &out, TriggerDashboard, root, branch, req.Project, instanceDir, s.NewStateBase, s.LegacyStateBase, services)
	resp := actionResponse{OK: err == nil && code == 0, Message: savedEnv(outcomes), Run: run}
	switch {
	case err != nil:
		resp.Message = "Variables saved, but nothing started again: " + err.Error()
	case code != 0: // a run stops at the first service that fails
		resp.Message = "Variables saved, but " + services[min(len(outcomes), len(services)-1)] + " did not start again."
	}
	writeActionResult(w, http.StatusOK, resp)
}

// savedEnv is what a save did, for a person.
func savedEnv(outcomes []lifecycle.EnvOutcome) string {
	var now, later []string
	for _, o := range outcomes {
		if o.Kind == lifecycle.EnvApplied {
			now = append(now, o.Service)
		} else if o.Detail != lifecycle.EnvUnknownService {
			later = append(later, o.Service)
		}
	}
	said := "Variables saved."
	if len(now) > 0 {
		said += " " + inventory.NameList(now) + " started again."
	}
	if len(later) > 0 {
		said += " " + inventory.NameList(later) + " will have them after the next start."
	}
	return said
}
