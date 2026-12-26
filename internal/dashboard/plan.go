package dashboard

import (
	"path/filepath"
	"strconv"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/learn"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// entryView is the entry of a repository (entry-links D12): State is recorded,
// guessed or none; Target is "service:port[path]", empty when unknown.
// Service and Port are the known target of a guess, for the copy command.
type entryView struct {
	State, Target, Service string
	Port                   int
}

// entryCommand is the copy-only command of a guessed entry: the guessed
// service and port when known, else the placeholders S and N. The page never
// runs it.
func entryCommand(v *entryView) string {
	service, port := "S", "N"
	if v != nil && v.Service != "" {
		service, port = v.Service, strconv.Itoa(v.Port)
	}
	return "stackfork learn record entry --service " + service + " --port " + port
}

// repoEntry reads the main checkout's knowledge; nil when there is none.
// With no entry recorded it shows the scan's proposal, when there is one.
func repoEntry(repo repos.Repo) *entryView {
	k, _, err := knowledge.LoadFor(repo.Path, repo.Path)
	if err != nil || k == nil {
		return nil
	}
	e := k.Entry
	guess := e == nil || e.Proposed
	if guess { // a stored proposal can predate a better heuristic: guess again
		e = learn.ProposeEntry(k)
	}
	v := &entryView{}
	if e != nil {
		v.Service, v.Port = e.Service, e.Port
	}
	if guess {
		k = &knowledge.Knowledge{Entry: e}
	}
	v.State, v.Target = k.EntryLine()
	return v
}

// planView is what the page of a repository says about its startup steps, for the mode that
// it uses. Startup has the steps themselves (project.go).
type planView struct {
	LoadError   string // knowledge.json exists but cannot be loaded
	From        string // where the steps come from, when nobody recorded them here
	Unsupported bool   // the configured mode is not one this plan supports
	Mode        string
	Modes       []string
	Steps       int
	NeedsTrust  bool     // the mode runs commands that somebody has to trust
	Diff        []string // the ones that nobody trusts here yet
	TrustTitle  string
	Refusal     string // why a Start would not begin
	Gap         string // a worktree prepares with fewer Compose files
}

// repoPlan is about the plan of the main checkout: the recorded one or, for a repository
// whose knowledge has no steps, the one that a Start would run. nil when there is none.
func (s *Server) repoPlan(repo repos.Repo, cfg *config.Config) *planView {
	k, from, err := knowledge.LoadFor(repo.Path, repo.Path)
	if err != nil { // the page says it
		return &planView{LoadError: err.Error()}
	}
	if k == nil || len(k.Plan.Steps) == 0 {
		return s.derivedPlan(repo, cfg)
	}
	mode := knowledge.ModeContainer
	if cfg != nil {
		mode, _ = cfg.ModeForPlan(repo.Path, k.Plan)
	}
	out := lifecycle.PlanView(s.NewStateBase, repo.Path, k, mode)
	v := &planView{Mode: out.Mode, Unsupported: !k.Plan.SupportsMode(mode), Steps: len(out.Steps) + secretsStep(repo, cfg), NeedsTrust: out.TrustNeeded, Diff: out.Diff}
	if from != repo.Path { // borrowed, read-only
		v.From = "from worktree " + filepath.Base(from) + " (verified)"
	}
	for _, m := range []string{knowledge.ModeContainer, knowledge.ModeHybrid} {
		if k.Plan.SupportsMode(m) {
			v.Modes = append(v.Modes, m)
		}
	}
	v.TrustTitle = "Host steps are not trusted on this machine yet"
	if _, _, ok := knowledge.ReadTrust(knowledge.TrustPath(s.NewStateBase, repo.Path)); ok {
		v.TrustTitle = "Host steps changed since you trusted them"
	}
	return v
}

// secretsStep is 1 when a Start resolves secrets before its first step.
func secretsStep(repo repos.Repo, cfg *config.Config) int {
	if hasSecretNames(repo.Path, cfg) {
		return 1
	}
	return 0
}

// startable: a repository that is not ready and has no prepared instance in its main
// checkout only says how to set it up. A Start would be refused, and to derive its steps
// costs git calls.
func startable(repo repos.Repo) bool {
	if repo.Readiness == repos.Ready {
		return true
	}
	for _, w := range repo.Worktrees {
		if w.Path == repo.Path && w.Instance != nil {
			return true
		}
	}
	return false
}

func (s *Server) derivedPlan(repo repos.Repo, cfg *config.Config) *planView {
	d, ok, err := s.derivedSteps(repo)
	if err != nil {
		return &planView{LoadError: err.Error()}
	}
	if !ok {
		return nil
	}
	v := &planView{Mode: d.Mode, Modes: []string{knowledge.ModeContainer}, Unsupported: d.Mode != knowledge.ModeContainer, Steps: len(d.Steps), Refusal: d.Refusal, Gap: d.Gap,
		From: "read from the files. Nobody recorded them"}
	if v.Steps > 0 {
		v.Steps += secretsStep(repo, cfg)
	}
	return v
}

// derivedSteps is what a Start of a repository with no recorded steps would run. Its result
// is kept until a scan or an action drops it.
func (s *Server) derivedSteps(repo repos.Repo) (plan lifecycle.DerivedPlan, ok bool, err error) {
	if s.DerivePlan == nil || !startable(repo) {
		return plan, false, nil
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
	return e.plan, e.err == nil, e.err
}
