package lifecycle

import (
	"errors"
	"maps"
	"slices"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// idleSelection checks the intended stack independently of what ps happens
// to return. An explicit mode starts only its targets and their dependencies.
func idleSelection(dir string, m *state.Manifest, actual map[string]string) bool {
	model, _ := snapshotModel(dir).(map[string]any)
	return len(actual) > 0 && checkIdleServices(model, m, actual) == nil
}

func activeForIdle(service map[string]any, enabled []string) bool {
	profiles, _ := service["profiles"].([]any)
	if len(profiles) == 0 || slices.Contains(enabled, "*") {
		return true
	}
	for _, profile := range profiles {
		if name, ok := profile.(string); ok && slices.Contains(enabled, name) {
			return true
		}
	}
	return false
}

// EnabledServices are the services that an up with these profiles and without
// service names starts, sorted.
func EnabledServices(dir string, profiles []string) []string {
	model, _ := snapshotModel(dir).(map[string]any)
	services, _ := model["services"].(map[string]any)
	var out []string
	for name, raw := range services {
		if service, _ := raw.(map[string]any); activeForIdle(service, profiles) {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// Enrollment has no container IDs. At transition time also require every
// selected service to be present and refuse any unexpected containers.
func checkIdleServices(model map[string]any, m *state.Manifest, actual map[string]string) error {
	invalid := errors.New("cannot verify the selected services for auto sleep")
	services, _ := model["services"].(map[string]any)
	queue := slices.Clone(m.UpServices)
	// Compose enables the profiles of an explicit target only when
	// the selected profiles do not already enable that target.
	enabled := slices.Clone(m.UpProfiles)
	for _, name := range queue {
		target, _ := services[name].(map[string]any)
		if activeForIdle(target, m.UpProfiles) {
			continue
		}
		profiles, _ := target["profiles"].([]any)
		for _, profile := range profiles {
			if value, ok := profile.(string); ok {
				enabled = append(enabled, value)
			}
		}
	}
	if len(queue) == 0 {
		for name, raw := range services {
			service, _ := raw.(map[string]any)
			if activeForIdle(service, enabled) {
				queue = append(queue, name)
			}
		}
	}
	seen := make(map[string]bool)
	var completed []string
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] {
			continue
		}
		service, ok := services[name].(map[string]any)
		if !ok || actual != nil && actual[name] == "" {
			return invalid
		}
		seen[name] = true
		deps, _ := service["depends_on"].(map[string]any)
		for _, dep := range dependsOn(service["depends_on"]) {
			edge, _ := deps[dep].(map[string]any)
			if edge["condition"] == "service_completed_successfully" {
				completed = append(completed, dep)
			}
			if edge["required"] == false {
				if actual != nil && actual[dep] == "" {
					continue
				}
				target, _ := services[dep].(map[string]any)
				if actual == nil && (target == nil || !activeForIdle(target, enabled)) {
					continue
				}
			}
			queue = append(queue, dep)
		}
	}
	// An optional dependency in an inactive profile can still be selected
	// explicitly or required by another service.
	for _, dep := range completed {
		if seen[dep] {
			return errors.New("setup jobs with service_completed_successfully require a manual start. Leave auto sleep off for this selection")
		}
	}
	if len(seen) == 0 || actual != nil && len(seen) != len(actual) {
		return invalid
	}
	return nil
}

func sameState(rows []compose.StatusRow, expected map[string]string, want string) bool {
	if len(rows) == 0 || len(rows) != len(expected) {
		return false
	}
	remaining := maps.Clone(expected)
	for _, row := range rows {
		if row.ID == "" || remaining[row.Service] != row.ID || row.State != want {
			return false
		}
		if want == "running" && row.Health != "" && row.Health != "healthy" {
			return false
		}
		delete(remaining, row.Service)
	}
	return true
}

func reconcileStop(dir string, p state.Idle, rows []compose.StatusRow) error {
	if sameState(rows, p.Services, "exited") {
		p.Pending = false
		return p.Save(dir)
	}
	// The stop can outlive its client. Even a fully running stack may
	// still exit. Let IdleObserve confirm it stayed up after the grace period.
	return errors.New("could not confirm sleep, check the services and start manually")
}
