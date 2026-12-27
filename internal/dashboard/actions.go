package dashboard

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
	"github.com/pedropinheiro75/stackfork/internal/redact"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// actionRequest is POST /api/actions' body (design.md D2).
type actionRequest struct {
	Action  string `json:"action"`
	Project string `json:"project"`
	Service string `json:"service,omitempty"`

	// Repo browser actions (start, worktree-add, fetch): the repo's path,
	// then an existing worktree's path or a branch without a worktree.
	Repo   string `json:"repo,omitempty"`
	Path   string `json:"path,omitempty"`
	Branch string `json:"branch,omitempty"`
	// FromMain: reset rebuilds the worktree from the main checkout's recipe.
	FromMain bool `json:"from_main,omitempty"`
	// Also: what the page said would stop together with a service, restart with a stop of
	// the proxy or go with a group (shown), nil when it did not look.
	Also *[]string `json:"also,omitempty"`
	// Mode is container or hybrid, for this start only, and "" is the one of the
	// repository. Sleep turns auto sleep on or off when the branch runs, nil when the
	// page did not ask.
	Mode  string `json:"mode,omitempty"`
	Sleep *bool  `json:"sleep,omitempty"`
	// App is the local app that a removal is about (inventory.HostInfo.ID): one with its
	// name can have come and gone since the page showed it.
	App string `json:"app,omitempty"`

	// trigger labels the run an "up" records; "" is the dashboard. "resume" also
	// takes the plain up path (no re-prepare, no plan steps) even for a hybrid plan.
	trigger string
}

type actionResponse struct {
	OK      bool   `json:"ok"`
	Message string `json:"message"`
	// Run and FailedStep end a streamed Start (design.md D12).
	Run        int    `json:"run,omitempty"`
	FailedStep string `json:"failed_step,omitempty"`
	// Command is what a person runs in a terminal when the page cannot
	// (no native dialog): the page shows it to copy.
	Command string `json:"command,omitempty"`
	// Cancelled says that a person did not agree in the native dialog: that is
	// no failure.
	Cancelled bool `json:"cancelled,omitempty"`
}

// validActions is design.md D4's whole action set. Nothing outside this
// set is ever dispatched, and down here never has a way to request
// --volumes - lifecycle.Options{} always leaves Volumes false.
var validActions = map[string]bool{
	"up": true, "down": true, "restart": true,
	"service-start": true, "service-stop": true, "host-remove": true, "host-clear": true,
	"proxy-up": true, "proxy-down": true, "proxy-reload": true,
	"free-space": true, "measure-disk": true, "idle-on": true, "idle-off": true, "idle-pin": true, "idle-unpin": true,
}

// grown says what else a stop would take along now, when it is more than the page showed:
// a service that needs this one can start while a person reads the question. A stop of the
// proxy restarts local apps.
func (s *Server) grown(req actionRequest, instanceDir string) error {
	if req.Also == nil { // not from a page that asked
		return nil
	}
	now, does := []string(nil), "stop"
	if req.Action == "proxy-down" {
		now, does = proxyNames(s.proxyApps()), "restart"
	} else {
		s.cache.stale()
		inv, err := s.collect()
		if err != nil {
			return err
		}
		if at := slices.IndexFunc(inv.Instances, func(in inventory.Instance) bool { return in.Project == req.Project }); at >= 0 {
			now = stopsWith(inv.Instances[at], instanceDir, req.Service)
		}
	}
	for _, name := range now {
		if !slices.Contains(*req.Also, name) {
			return fmt.Errorf("%s runs now and would %s too. Nothing changed. Try again: the question names it now", name[strings.LastIndexAny(name, ":/")+1:], does)
		}
	}
	return nil
}

// stillRunning is the answer to a second action on the same branch, or on the proxy.
const stillRunning = "another action is still running"

// proxyLockKey is the mutex key for the three proxy-* actions, and diskLockKey the one for
// free-space, which takes minutes. They are not scoped to one project.
const (
	proxyLockKey = "\x00proxy"
	diskLockKey  = "\x00disk"
)

// handleActions is the D5 security boundary (token, then Origin) plus the
// D4 action dispatch: up, down (no volumes), restart, service-start/
// service-stop, proxy-up/down/reload, each running through the exact
// function the matching CLI subcommand calls (internal/lifecycle), one at
// a time per project (task 4.2).
func (s *Server) handleActions(w http.ResponseWriter, r *http.Request) {
	if !s.tokenValid(r) {
		http.Error(w, "missing or invalid token", http.StatusForbidden)
		return
	}
	if !s.originAllowed(r.Header.Get("Origin")) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}

	var req actionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if repoActions[req.Action] {
		s.handleRepoAction(w, req)
		return
	}
	switch req.Action { // not in validActions: those never delete a volume with a name
	case "remove":
		s.handleRemove(w, req.Project)
		return
	case "prune":
		s.handlePrune(w, req)
		return
	}
	if !validActions[req.Action] {
		http.Error(w, "unknown action", http.StatusBadRequest)
		return
	}
	if req.Action == "measure-disk" { // it only reads, also while something else runs
		s.lookAtDisk(diskTTL, true)
		writeActionResult(w, http.StatusOK, actionResponse{OK: true, Message: "measuring"})
		return
	}
	lockKey := req.Project
	switch {
	case strings.HasPrefix(req.Action, "proxy-"):
		lockKey = proxyLockKey
	case req.Action == "free-space":
		lockKey = diskLockKey
	}
	if lockKey == "" {
		writeActionResult(w, http.StatusBadRequest, actionResponse{Message: "project is required"})
		return
	}
	if !s.tryLockProject(lockKey) {
		writeActionResult(w, http.StatusConflict, actionResponse{Message: stillRunning})
		return
	}
	defer s.unlockProject(lockKey)

	writeActionResult(w, http.StatusOK, s.runAction(req))
}

// runAction dispatches one already-locked, already-validated action.
func (s *Server) runAction(req actionRequest) actionResponse {
	switch req.Action {
	case "idle-on", "idle-off", "idle-pin", "idle-unpin":
		if err := s.setIdle(req.Project, strings.TrimPrefix(req.Action, "idle-")); err != nil {
			return actionResponse{Message: err.Error()}
		}
		return actionResponse{OK: true, Message: "Sleep settings saved"}
	case "up", "down", "restart", "service-start", "service-stop", "host-remove", "host-clear":
		instanceDir, root, branch, info, err := s.resolveInstance(req.Project)
		if err != nil {
			return actionResponse{Message: err.Error()}
		}
		name, isHost := hostName(info, req.Service)
		if isHost && req.Action != "up" && req.Action != "down" {
			return s.hostAction(req, name, instanceDir, root)
		}
		if req.Action == "host-remove" || req.Action == "host-clear" {
			return actionResponse{Message: req.Service + " is not a host app"}
		}
		var out bytes.Buffer
		var cascaded []string
		opts := lifecycle.Options{Cascaded: &cascaded, Locked: true}
		// service-start/service-stop (fix 5) are distinct action names
		// from the stack-level up/down since they act on one container,
		// not the whole instance; they run through lifecycle.Execute's
		// "start"/"stop" actions, the same ones `stackfork start SERVICE`/
		// `stackfork stop SERVICE` use.
		lifecycleAction := req.Action
		var apps []string // local apps that a restart of the whole branch restarts too
		switch req.Action {
		case "up":
			// Start and resume bring back what the last start asked for. A stop
			// clears the record.
			opts.Profiles = info.UpProfiles
		case "restart":
			opts.Service = req.Service
			if req.Service == "" {
				if opts.Targets, apps, err = s.restartTargets(req.Project); err != nil {
					return actionResponse{Message: err.Error()}
				}
			}
		case "service-start":
			lifecycleAction, opts.Service = "start", req.Service
		case "service-stop":
			lifecycleAction, opts.Service = "stop", req.Service
		}
		if req.Action == "up" && req.trigger == "" && s.StartEnv != nil && planRunsHost(root) {
			// lifecycle.Execute only knows compose; a hybrid up runs the plan.
			// StartEnv starts the checkout's current branch: it must be this instance's.
			if cur, _ := exec.Command("git", "-C", root, "rev-parse", "--abbrev-ref", "HEAD").Output(); strings.TrimSpace(string(cur)) != branch {
				return actionResponse{Message: fmt.Sprintf("%s is now on %s, not %s; switch back or start it from Repositories", root, strings.TrimSpace(string(cur)), branch)}
			}
			if err := s.StartEnv(&out, &out, StartRequest{Checkout: root, Branch: branch, Trigger: TriggerDashboard}); err != nil {
				return actionResponse{Message: err.Error()}
			}
			return actionResponse{OK: true, Message: "up complete"}
		}
		main := repos.MainOrSelf(root)
		compose := func(so, se io.Writer) (int, error) {
			// Serialize Compose and its intent changes with CLI operations.
			lock, err := state.AcquireLock(filepath.Join(instanceDir, ".lock"))
			if err != nil {
				return 0, err
			}
			defer lock.Release()
			if req.Action == "service-stop" { // with the lock: nobody starts one more meanwhile
				if err := s.grown(req, instanceDir); err != nil {
					return 0, err
				}
			}
			return lifecycle.Execute(so, se, lifecycleAction, root, branch, req.Project, instanceDir,
				s.NewStateBase, s.LegacyStateBase, opts)
		}
		var code int
		if lifecycleAction == "up" { // a failed up leaves seeded:false for the next up
			mode := lifecycle.PlanMode(root, main)
			resume := req.trigger == TriggerResume
			if resume { // what the mode starts: a host app's replaced service stays down, and the record says so
				if k, _, kerr := knowledge.LoadFor(root, main); kerr == nil && k != nil {
					if names, all, serr := lifecycle.StartedServices(instanceDir, k.Plan, mode); serr == nil && !all {
						opts.Services, opts.Whole = names, &lifecycle.Selection{Services: names}
					}
				}
			}
			rec, berr := runs.Begin(instanceDir, runs.Meta{Command: "up", Trigger: cmp.Or(req.trigger, TriggerDashboard), Mode: mode, Project: req.Project,
				Branch: branch, Out: &out, Secrets: func() []redact.Secret { return opts.Secrets.Redactions() }})
			if berr != nil { // another run owns the instance: nothing runs
				return actionResponse{Message: berr.Error()}
			}
			rec.SetRetry(lifecycle.UpRetry(req.Project, opts.Profiles))
			if m, _ := state.ReadManifest(filepath.Join(instanceDir, "manifest.json")); resume && m != nil && m.SeedPending {
				rec.Step("seed", knowledge.KindExec, "seed").Skip("seed pending; run Start or stackfork seed")
			}
			var perr error
			if opts.Secrets, perr = lifecycle.InstancePreflight(rec, &out, root, instanceDir, true); perr != nil {
				rec.Finish(perr)
				return actionResponse{Message: out.String() + perr.Error()}
			}
			res := lifecycle.UpAndSeed(&out, &out, lifecycle.UpSeed{
				Secrets: opts.Secrets,
				Run:     rec, Root: root, Main: main, Branch: branch, Project: req.Project, InstanceDir: instanceDir,
				NewBase: s.NewStateBase, LegacyBase: s.LegacyStateBase, Mode: mode,
				Plan: lifecycle.LoadPlan(root, main), Seed: !resume, Compose: compose,
			})
			runErr := res.RunError(rec, req.Project)
			if res.Err == nil && res.Code == 0 && runErr == nil {
				base := []string{"--root", root, "--state-dir", s.NewStateBase, "--legacy-state-dir", s.LegacyStateBase}
				if herr := lifecycle.StartHostApps(rec, &out, base, root, main, instanceDir, s.NewStateBase, s.LegacyStateBase, mode, lifecycle.LoadPlan(root, main)); herr != nil {
					runErr, res.Err = herr, herr
				}
			}
			rec.Finish(runErr)
			code, err = res.Code, res.Err
		} else {
			if lifecycleAction == "start" {
				// A Start records no run: the secrets step writes to out and nothing
				// resolves later (review I1), so no 1Password prompt comes from here.
				var perr error
				if opts.Secrets, perr = lifecycle.StartSecrets(&out, root, instanceDir, []string{opts.Service}, true); perr != nil {
					return actionResponse{Message: out.String() + perr.Error()}
				}
			}
			if req.Action != "restart" || req.Service != "" || len(opts.Targets) > 0 {
				code, err = compose(&out, &out)
			}
			// The supervisor of a local app takes the instance lock, so these come after.
			for _, app := range apps {
				if err == nil && code == 0 {
					err = lifecycle.HostRestart(&out, root, instanceDir, app, s.NewStateBase, s.LegacyStateBase)
				}
			}
		}
		resp := execResult(lifecycleAction, code, err, out.String())
		if resp.OK && len(cascaded) > 0 { // a cascading stop says what else it stopped
			resp.Message = fmt.Sprintf("stopped %s and its dependents: %s", req.Service, strings.Join(cascaded, ", "))
		}
		return resp
	case "proxy-up":
		port, err := proxy.ReadPort(s.NewStateBase)
		if err != nil {
			return actionResponse{Message: err.Error()}
		}
		info, err := lifecycle.ProxyUp(s.NewStateBase, s.LegacyStateBase, port)
		if err != nil {
			return actionResponse{Message: err.Error()}
		}
		msg := fmt.Sprintf("proxy running on port %d", info.Port)
		return actionResponse{OK: true, Message: msg + s.restartForProxy("proxy up", nil)}
	case "proxy-down":
		if err := s.grown(req, ""); err != nil {
			return actionResponse{Message: err.Error()}
		}
		if _, err := lifecycle.ProxyDown(s.NewStateBase); err != nil {
			return actionResponse{Message: err.Error()}
		}
		return actionResponse{OK: true, Message: "proxy stopped" + s.restartForProxy("proxy down", req.Also)}
	case "proxy-reload":
		if err := lifecycle.ProxyReload(s.NewStateBase, s.LegacyStateBase); err != nil {
			return actionResponse{Message: err.Error()}
		}
		return actionResponse{OK: true, Message: "proxy reloaded"}
	case "free-space":
		return s.freeSpace(req.Service, req.Also)
	default:
		return actionResponse{Message: "unknown action"}
	}
}

// restartTargets are what a restart of the whole branch acts on. Without Docker
// it refuses: the local servers alone are not the branch.
func (s *Server) restartTargets(project string) (services, apps []string, err error) {
	inv, err := s.collect()
	if err != nil {
		return nil, nil, err
	}
	if inv.Docker.Silent() {
		return nil, nil, errors.New("Docker does not answer. Start Docker, then try again")
	}
	for _, in := range inv.Instances {
		if in.Project == project {
			services, apps = in.RestartTargets()
		}
	}
	if len(services)+len(apps) == 0 {
		return nil, nil, errors.New("nothing runs here to restart; use Start")
	}
	return services, apps, nil
}

// setIdle changes when an environment sleeps (lifecycle.ConfigureIdle), and tells the proxy.
func (s *Server) setIdle(project, op string) error {
	dir, _, _, _, err := s.resolveInstance(project)
	if err != nil {
		return err
	}
	if err := lifecycle.ConfigureIdle(dir, op, 30); err != nil {
		return err
	}
	if op == "on" || op == "off" {
		var warnings bytes.Buffer
		lifecycle.ReloadProxyIfRunning(&warnings, s.NewStateBase, s.LegacyStateBase)
		if warnings.Len() > 0 {
			return errors.New("Saved. Reload the proxy to apply the change.") //nolint:staticcheck // a sentence for the page
		}
	}
	return nil
}

// restartForProxy restarts the host apps the proxy change moved, under each
// project's action lock, and says what went wrong (empty when nothing did). also is what
// the question named, nil when nobody asked: a branch whose run ended since then keeps its
// apps as they are, and so does an app that started since then next to a named one.
func (s *Server) restartForProxy(what string, also *[]string) string {
	var out bytes.Buffer
	err := lifecycle.RestartHostAppsForProxy(&out, what, s.NewStateBase, s.LegacyStateBase, func(project string) (func(), bool) {
		named := also == nil || slices.ContainsFunc(*also, func(name string) bool { return strings.HasPrefix(name, project+"/") })
		if !named || !s.tryLockProject(project) {
			return nil, false
		}
		return func() { s.unlockProject(project) }, true
	}, func(project, app string) bool { return also == nil || slices.Contains(*also, project+"/"+app) })
	if err != nil {
		return "; host apps did not all restart: " + err.Error()
	}
	return ""
}

// planRunsHost reports whether the checkout's plan, in this machine's mode
// for the repo, runs a host command: a host step or an exec step on the host.
func planRunsHost(root string) bool {
	main := repos.MainOrSelf(root)
	k, _, err := knowledge.LoadFor(root, main)
	if err != nil || k == nil {
		return false
	}
	mode := lifecycle.PlanMode(root, main) // the mode the run itself uses (same main, so the same answer)
	run, _ := k.Plan.ForMode(mode)
	for _, st := range run {
		if st.Kind == knowledge.KindHost || st.IsHostExec() {
			return true
		}
	}
	return false
}

// hostName reports whether service is a host process row ("host:NAME" with
// NAME recorded in HostProcs). Plain names always belong to compose.
func hostName(info *state.Manifest, service string) (string, bool) {
	name, ok := strings.CutPrefix(service, "host:")
	if !ok {
		return "", false
	}
	_, ok = info.HostProcs[name]
	return name, ok
}

// hostAction runs service-stop, service-start or restart on a host process
// row: the host commands, not docker. Start of an exited row is a restart
// from the recorded command line.
func (s *Server) hostAction(req actionRequest, name, instanceDir, root string) actionResponse {
	var errBuf bytes.Buffer
	var err error
	switch req.Action {
	case "service-stop":
		var dependents []string
		dependents, err = lifecycle.StopHostCascadeLocked(&errBuf, root, instanceDir, name, s.NewStateBase, s.LegacyStateBase, func() error { return s.grown(req, instanceDir) })
		if err == nil && len(dependents) > 0 {
			return actionResponse{OK: true, Message: fmt.Sprintf("stopped %s and its dependents: %s", name, strings.Join(dependents, ", "))}
		}
	case "host-remove", "host-clear": // a clear is only for a command that finished
		err = lifecycle.ForgetHostLocked(&errBuf, instanceDir, name, s.NewStateBase, s.LegacyStateBase, func(proc state.HostProc) error {
			app := inventory.InspectHost(instanceDir, name, proc)
			if req.App != "" && req.App != app.ID || req.Action == "host-clear" && (req.App == "" || !app.Finished()) {
				return fmt.Errorf("%s is not the one that the list had. Nothing changed", name)
			}
			return nil
		})
	default:
		err = lifecycle.HostRestart(&errBuf, root, instanceDir, name, s.NewStateBase, s.LegacyStateBase)
	}
	if err != nil {
		return actionResponse{Message: err.Error()}
	}
	return actionResponse{OK: true, Message: req.Action + " complete"}
}

// execResult turns a lifecycle.Execute outcome into the response the page
// shows: a Go error (a refused guard, e.g. the branch-switch or busy-port
// checks) surfaces its own text unchanged, a nonzero docker exit code
// surfaces the command's own combined output, and success gets a short
// confirmation.
func execResult(action string, code int, err error, output string) actionResponse {
	if err != nil {
		return actionResponse{Message: err.Error()}
	}
	if code != 0 {
		msg := strings.TrimSpace(output)
		if msg == "" {
			msg = fmt.Sprintf("%s exited with status %d", action, code)
		}
		return actionResponse{Message: msg}
	}
	return actionResponse{OK: true, Message: action + " complete"}
}

func writeActionResult(w http.ResponseWriter, status int, resp actionResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(resp) //nolint:errcheck // response already committed; nothing to do with a write error here
}

// tokenValid checks the X-Stackfork-Token header against the per-process
// token (design.md D5).
func (s *Server) tokenValid(r *http.Request) bool {
	token := r.Header.Get("X-Stackfork-Token")
	return token != "" && token == s.Token
}

// tryLockProject and unlockProject implement design.md D4's "actions run
// one at a time per instance"; a second request while one is running for
// the same key gets 409.
func (s *Server) tryLockProject(key string) bool {
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	if s.actionsRun[key] {
		return false
	}
	s.actionsRun[key] = true
	return true
}

// Running counts the actions in flight (start, up, run...), so a shutdown
// can wait for them instead of killing a start halfway.
func (s *Server) Running() int {
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	return len(s.actionsRun)
}

// ActionLocked reports whether an action runs for the instance now; the live
// loop skips a reconcile then (add-live-mode D9).
func (s *Server) ActionLocked(project string) bool {
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	return s.actionsRun[project]
}

func (s *Server) unlockProject(key string) {
	s.actionMu.Lock()
	defer s.actionMu.Unlock()
	delete(s.actionsRun, key)
}

// resolveInstance finds an instance's directory, root and branch from its
// project name, in whichever state directory its prefix names (task
// 4.2/4.3). Every dashboard-triggered action and log request goes through
// this, so a project name is always resolved to a real, on-disk manifest
// before any docker command runs.
func (s *Server) resolveInstance(project string) (instanceDir, root, branch string, info *state.Manifest, err error) {
	if !identity.InstancePattern.MatchString(project) {
		return "", "", "", nil, fmt.Errorf("invalid project name %q", project)
	}
	base := s.NewStateBase
	if identity.IsLegacyInstance(project) {
		base = s.LegacyStateBase
	}
	instanceDir = filepath.Join(base, project)
	info, err = state.ReadManifest(filepath.Join(instanceDir, "manifest.json"))
	if err != nil {
		return "", "", "", nil, err
	}
	if info == nil {
		return "", "", "", nil, fmt.Errorf("no such instance %q", project)
	}
	return instanceDir, info.Root, info.Branch, info, nil
}
