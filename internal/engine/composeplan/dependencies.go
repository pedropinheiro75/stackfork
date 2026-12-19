package composeplan

import (
	"errors"
	"maps"
	"slices"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// Launch is one attempt to run a validated project. A restored generation
// gets a new handle. The supervisor owns admission and retirement.
type Launch struct {
	plan       Plan
	generation uint64
	needs      map[string][]requirement
}

type requirement struct{ service, condition string }

// PlanLaunch accepts required dependencies in the rendered Compose form.
// Keep FromIsolated strict for callers that cannot enforce dependencies.
func PlanLaunch(model any, root, branch string, available guest.Budget, generation uint64) (*Launch, error) {
	if generation == 0 {
		return nil, ErrIdentity
	}
	m, _ := model.(object)
	services, _ := m["services"].(object)
	if len(m) != 3 || len(services) == 0 || len(services) > 16 {
		return nil, ErrUnsupported
	}
	l := &Launch{generation: generation, needs: make(map[string][]requirement)}
	plain := make(object)
	for name, raw := range services {
		service, ok := raw.(object)
		if !ok || len(service) > 9 {
			return nil, ErrUnsupported
		}
		l.needs[name] = nil
		plain[name] = service
		value, present := service["depends_on"]
		if !present {
			continue
		}
		deps, _ := value.(object)
		if len(deps) == 0 || len(deps) >= len(services) {
			return nil, ErrUnsupported
		}
		for _, dep := range slices.Sorted(maps.Keys(deps)) {
			rule, _ := deps[dep].(object)
			if _, exists := services[dep]; !exists || len(rule) != 2 || rule["required"] != true {
				return nil, ErrUnsupported
			}
			condition, _ := rule["condition"].(string)
			switch condition {
			case "service_started", "service_healthy", "service_completed_successfully":
				l.needs[name] = append(l.needs[name], requirement{dep, condition})
			default:
				return nil, ErrUnsupported
			}
		}
		trimmed := maps.Clone(service)
		delete(trimmed, "depends_on")
		plain[name] = trimmed
	}
	if l.cyclic() {
		return nil, ErrUnsupported
	}
	independent := maps.Clone(m)
	independent["services"] = plain
	plan, err := FromIsolated(independent, root, branch, available)
	if err != nil {
		return nil, err
	}
	l.plan = plan
	return l, nil
}

func (l *Launch) cyclic() bool {
	visiting, done := map[string]bool{}, map[string]bool{}
	var visit func(string) bool
	visit = func(name string) bool {
		if done[name] {
			return false
		}
		if visiting[name] {
			return true
		}
		visiting[name] = true
		for _, req := range l.needs[name] {
			if visit(req.service) {
				return true
			}
		}
		delete(visiting, name)
		done[name] = true
		return false
	}
	for name := range l.needs {
		if visit(name) {
			return true
		}
	}
	return false
}

// Plan returns the service specifications. Use Check before each start.
func (l *Launch) Plan() Plan {
	return Plan{Project: l.plan.Project, Services: slices.Clone(l.plan.Services)}
}

var ErrObservation = errors.New("invalid guest dependency observation")

// Observation belongs to the launch that produced it. Use stopped for
// manual stops, even if the process returned exit code zero.
type Observation struct {
	Launch   *Launch
	Service  string
	State    string // running, exited or stopped
	Health   string // starting, healthy, unhealthy or the empty string
	ExitCode *int   // required only for a natural exit
}

func (o Observation) valid() bool {
	switch o.State {
	case "running":
		return o.ExitCode == nil && (o.Health == "" || o.Health == "starting" || o.Health == "healthy" || o.Health == "unhealthy")
	case "exited":
		return o.Health == "" && o.ExitCode != nil && *o.ExitCode >= 0 && *o.ExitCode <= 255
	case "stopped":
		return o.Health == "" && o.ExitCode == nil
	}
	return false
}

type Decision struct {
	Ready   bool
	Blocked []Blocker
}

type Blocker struct{ Service, Reason string }

// Check evaluates the direct prerequisites of one service in name order.
// The caller supplies one current snapshot and the saved launch identity.
// A decision does not reserve capacity or authorize a later start.
func (l *Launch) Check(project string, generation uint64, target string, rows []Observation) (Decision, error) {
	if l == nil || generation == 0 || generation != l.generation || project != l.plan.Project || len(rows) > len(l.needs) {
		return Decision{}, ErrObservation
	}
	deps, ok := l.needs[target]
	if !ok {
		return Decision{}, ErrObservation
	}
	observed := make(map[string]Observation, len(rows))
	for _, row := range rows {
		if _, exists := l.needs[row.Service]; !exists || row.Launch != l || observed[row.Service].Launch != nil || !row.valid() {
			return Decision{}, ErrObservation
		}
		observed[row.Service] = row
	}
	var blocked []Blocker
	for _, dep := range deps {
		if reason := dep.blockedBy(observed[dep.service]); reason != "" {
			blocked = append(blocked, Blocker{dep.service, reason})
		}
	}
	return Decision{Ready: len(blocked) == 0, Blocked: blocked}, nil
}

func (r requirement) blockedBy(o Observation) string {
	switch o.State {
	case "running":
		switch r.condition {
		case "service_started":
			return ""
		case "service_healthy":
			if o.Health == "healthy" {
				return ""
			}
			if o.Health == "" {
				return "no health observation"
			}
			return o.Health
		}
		return "running"
	case "exited":
		if *o.ExitCode != 0 {
			return "failed"
		}
		if r.condition == "service_completed_successfully" {
			return ""
		}
		return "exited"
	case "stopped":
		return "stopped"
	default:
		return "missing"
	}
}
