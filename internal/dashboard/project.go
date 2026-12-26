package dashboard

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
)

// projectJSON is GET /api/project (docs/design/project-page/api.md): how a repository
// starts in each mode, and the last run of each checkout.
type projectJSON struct {
	Name        string            `json:"name"`
	Path        string            `json:"path"`
	DefaultMode string            `json:"default_mode"`
	Modes       []string          `json:"modes"`
	Checkout    string            `json:"checkout"` // the one whose earlier runs the steps carry, or ""
	Checkouts   []projectCheckout `json:"checkouts"`
	Workflow    map[string]any    `json:"workflow"`
}

type projectCheckout struct {
	Key     string          `json:"key"`            // main, or the path of a worktree
	Branch  string          `json:"branch"`         // as a person reads it
	Project string          `json:"project"`        // its environment, or ""
	Lane    int             `json:"lane,omitempty"` // the colour of the branch; 0 for the one the others fork from
	LastRun *projectLastRun `json:"last_run"`
}

type projectLastRun struct {
	ID         int                    `json:"id"`
	Command    string                 `json:"command"`
	Outcome    string                 `json:"outcome"`
	Mode       string                 `json:"mode"`
	FailedStep string                 `json:"failed_step"`
	StartedAt  time.Time              `json:"started_at"`
	DurationMS int64                  `json:"duration_ms"`
	Steps      map[string]projectStep `json:"steps"`
}

type projectStep struct {
	State  string `json:"state"`
	MS     int64  `json:"ms"`
	Reason string `json:"reason"`
	// LogTail is the end of a failed step's log. Logs are redacted when
	// written (the runs writer), so nothing is redacted again here.
	LogTail string `json:"log_tail,omitempty"`
}

func projectError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg}) //nolint:errcheck // client gone
}

// projectRepo finds the repo of ?name= (and ?path= when two share a name). It answers
// itself when there is none.
func (s *Server) projectRepo(w http.ResponseWriter, r *http.Request) (*repos.Repo, bool) {
	repo, code, problem := s.repoNamed(r.URL.Query().Get("name"), r.URL.Query().Get("path"))
	if repo == nil {
		projectError(w, code, problem)
	}
	return repo, repo != nil
}

// handleProject is what the tab Startup of a repository reads
// (docs/design/project-page/api.md): one response from the scan, the runs, the knowledge
// and the config that the dashboard already reads. Read-only.
func (s *Server) handleProject(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.projectRepo(w, r)
	if !ok {
		return
	}
	cfg, err := config.Load()
	if err != nil {
		cfg = &config.Config{}
	}
	q := r.URL.Query()
	out := s.projectFor(*repo, cfg, q.Get("checkout"), q.Has("checkout"))
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out) //nolint:errcheck // client gone
}

// projectFor builds the read model. checkout is the key of the one whose earlier runs the
// steps carry. While nobody chose one it is the one with the newest run that ended.
func (s *Server) projectFor(repo repos.Repo, cfg *config.Config, checkout string, chosen bool) projectJSON {
	out := projectJSON{Name: repo.Name, Path: repo.Path, Modes: []string{}, Checkout: checkout, Checkouts: []projectCheckout{}, Workflow: map[string]any{}}
	k, _, err := knowledge.LoadFor(repo.Path, repo.Path)
	if err != nil {
		k = nil
	}
	plan, derived, sources := knowledge.Plan{}, true, map[string]string{}
	if k != nil && len(k.Plan.Steps) > 0 {
		plan, derived = k.Plan, false
	} else if d, ok := s.derivedSteps(repo); ok {
		for _, st := range d.Steps {
			plan.Steps = append(plan.Steps, st.Step)
			sources[st.ID] = st.Source
		}
	}
	for _, m := range []string{knowledge.ModeContainer, knowledge.ModeHybrid} {
		if plan.SupportsMode(m) {
			out.Modes = append(out.Modes, m)
		}
	}
	out.DefaultMode, _ = cfg.ModeForPlan(repo.Path, plan)
	wts := append([]repos.Worktree{}, repo.Worktrees...)
	sort.SliceStable(wts, func(i, j int) bool {
		if wts[i].Main != wts[j].Main {
			return wts[i].Main
		}
		return wts[i].Branch < wts[j].Branch
	})
	opensAt, dirs, newest := "", map[string]string{}, time.Time{}
	for _, wt := range wts {
		c := projectCheckout{Key: wt.Path, Branch: branchLabel(wt.Branch)}
		if wt.Main {
			c.Key = "main"
		}
		if wt.Instance != nil {
			c.Project, c.Lane = wt.Instance.Project, wt.Instance.Lane
			if dir, _, _, _, err := s.resolveInstance(c.Project); err == nil {
				dirs[c.Key] = dir
				if run := runs.Latest(dir); run != nil {
					c.LastRun = lastRun(dir, run)
					if !chosen && run.Outcome != runs.Running && run.StartedAt.After(newest) {
						out.Checkout, newest = c.Key, run.StartedAt
					}
				}
			}
			if wt.Main {
				opensAt = openURL(wt.Instance.View)
			}
		}
		out.Checkouts = append(out.Checkouts, c)
	}

	opts := lifecycle.GraphOpts{Root: repo.Path, Main: repo.Path, K: k, Derived: derived, Sources: sources, StateBase: s.NewStateBase,
		HasSecrets: hasSecretNames(repo.Path, cfg), EntryURL: opensAt}
	if e := repoEntry(repo); e != nil {
		opts.EntryTarget = e.Target
	}
	for _, m := range []string{knowledge.ModeContainer, knowledge.ModeHybrid} {
		g := lifecycle.PlanGraph(plan, m, opts)
		attachRecentRuns(&g, dirs[out.Checkout])
		out.Workflow[m] = g
	}
	return out
}

// openURL is where Open App goes, or "". Only the gateway can recover missing services.
func openURL(v inventory.View) string {
	if a := v.Action(inventory.ActOpen); a != nil {
		return a.URL
	}
	if a := v.Action(inventory.ActWake); a != nil && v.Live {
		return a.URL
	}
	return ""
}

const (
	logTailLines = 30
	logTailBytes = 8 << 10
)

func lastRun(dir string, r *runs.Run) *projectLastRun {
	l := &projectLastRun{ID: r.ID, Command: r.Command, Outcome: r.Outcome, Mode: r.Mode, FailedStep: r.FailedStep(),
		StartedAt: r.StartedAt, DurationMS: r.DurationMS, Steps: map[string]projectStep{}}
	for _, st := range r.Steps {
		ps := projectStep{State: st.State, MS: st.DurationMS, Reason: st.Reason}
		if st.State == runs.Failed {
			if b, err := runs.Log(dir, r.ID, st.ID); err == nil {
				ps.LogTail = tailLines(string(b), logTailLines)
			}
		}
		l.Steps[st.ID] = ps
	}
	return l
}

func tailLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := strings.Join(lines, "\n")
	if len(out) > logTailBytes {
		out = out[len(out)-logTailBytes:]
		if i := strings.IndexByte(out, '\n'); i >= 0 && i < len(out)-1 { // start on a whole line
			out = out[i+1:]
		}
	}
	return out
}

// attachRecentRuns gives each step node the last 3 runs that ran it (newest first).
func attachRecentRuns(g *lifecycle.Graph, dir string) {
	if dir == "" {
		return
	}
	all, _ := runs.List(dir) //nolint:errcheck // an unreadable history just shows none
	for i := range g.Nodes {
		n := &g.Nodes[i]
		if n.Kind != "step" {
			continue
		}
		for _, r := range all {
			for _, st := range r.Steps {
				if st.ID == n.ID && len(n.RecentRuns) < 3 {
					n.RecentRuns = append(n.RecentRuns, lifecycle.NodeRun{ID: r.ID, State: st.State, MS: st.DurationMS, StartedAt: st.StartedAt, Reason: st.Reason})
				}
			}
		}
	}
}

// derivedSteps is what a Start of a repo with no recorded steps would run,
// from the same per-repo cache the Repos list uses.
func (s *Server) derivedSteps(repo repos.Repo) (lifecycle.DerivedPlan, bool) {
	if s.DerivePlan == nil || !startable(repo) {
		return lifecycle.DerivedPlan{}, false
	}
	s.repos.mu.Lock()
	e, ok := s.repos.derived[repo.Path]
	insts := s.repos.insts
	s.repos.mu.Unlock()
	if !ok {
		e.plan, e.err = s.DerivePlan(repo.Path, insts)
		s.repos.mu.Lock()
		if s.repos.derived == nil {
			s.repos.derived = map[string]derivedEntry{}
		}
		s.repos.derived[repo.Path] = e
		s.repos.mu.Unlock()
	}
	return e.plan, e.err == nil
}
