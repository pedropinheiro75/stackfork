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
	services, _ := model["services"].(map[string]any)
	queue := slices.Clone(m.UpServices)
	if len(queue) == 0 {
		for name, raw := range services {
			service, _ := raw.(map[string]any)
			profiles, _ := service["profiles"].([]any)
			active := len(profiles) == 0 || slices.Contains(m.UpProfiles, "*")
			for _, profile := range profiles {
				name, _ := profile.(string)
				active = active || slices.Contains(m.UpProfiles, name)
			}
			if active {
				queue = append(queue, name)
			}
		}
	}
	seen := make(map[string]bool)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] {
			continue
		}
		service, ok := services[name].(map[string]any)
		if !ok || actual[name] == "" {
			return false
		}
		seen[name] = true
		// A URL wake must never replay a completed setup job.
		deps, _ := service["depends_on"].(map[string]any)
		for _, dep := range dependsOn(service["depends_on"]) {
			edge, _ := deps[dep].(map[string]any)
			if edge["required"] == false && actual[dep] == "" {
				continue
			}
			if edge["condition"] == "service_completed_successfully" {
				return false
			}
			queue = append(queue, dep)
		}
	}
	return len(seen) > 0 && len(seen) == len(actual)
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
	err := errors.New("could not confirm sleep, check the services and start manually")
	if sameState(rows, p.Services, "running") {
		return errors.Join(err, p.Awake(dir))
	}
	return err
}
