package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/metrics"
)

// sampler returns the server's sampler, built on first use. It samples every
// instance, whichever repo asks. StartSampler runs it (the CLI sets it; with
// none, as in tests, nothing ticks on its own).
func (s *Server) sampler() *metrics.Sampler {
	s.smOnce.Do(func() {
		if s.sm != nil {
			return
		}
		s.sm = metrics.New(func() []metrics.Target {
			inv, _ := s.collect() //nolint:errcheck // an empty inventory just means nothing to sample
			var all []metrics.Target
			for _, in := range inv.Instances {
				all = append(all, resourceTargets(in)...)
			}
			return all
		})
		if s.StartSampler != nil {
			s.StartSampler(s.sm, s.done)
		}
	})
	return s.sm
}

// resourceTargets maps an instance's services to what the sampler measures:
// containers by service name, host apps by the numbers the inventory took
// from ps.
func resourceTargets(in inventory.Instance) []metrics.Target {
	var out []metrics.Target
	for _, sv := range in.Services {
		t := metrics.Target{Project: in.Project, Checkout: in.Branch, Service: sv.Name, Where: "docker", Image: sv.Image, State: resourceState(sv.State)}
		t.ContainerIDs = sv.ContainerIDs
		switch {
		case sv.Host != nil:
			t.Service, t.Where, t.Kind, t.Image, t.PID = sv.Label, "host", "host-app", "", sv.Host.PID
			t.HostMeasured, t.HostCPU, t.HostRSS = sv.Host.Measured, sv.Host.CPUPercent, sv.Host.RSSBytes
			t.StartedAt, _ = time.Parse(time.RFC3339, sv.Host.StartedAt)
		case compose.DatabaseService(map[string]interface{}{"image": sv.Image}):
			t.Kind = "database"
		case compose.UtilityService(map[string]interface{}{"image": sv.Image}):
			t.Kind = "utility"
		default:
			t.Kind = "app"
		}
		out = append(out, t)
	}
	return out
}

func resourceState(s string) string {
	switch s {
	case inventory.StateRunning:
		return "running"
	case inventory.StateWaiting, "starting", "restarting", "created":
		return "starting"
	}
	return "stopped"
}

// handleProjectResources serves the resource samples of a repository, by its
// name or by one of its environments (docs/design/project-page/api.md).
func (s *Server) handleProjectResources(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	rng := map[string]time.Duration{"15m": 15 * time.Minute, "1h": time.Hour, "6h": 6 * time.Hour}[q.Get("range")]
	if rng == 0 {
		resourcesError(w, http.StatusBadRequest, "range must be 15m, 1h or 6h")
		return
	}
	inv, _ := s.collect() //nolint:errcheck // partial inventory is still shown
	mine := map[string]bool{}
	if project := q.Get("project"); project != "" {
		// the page of a branch: its repository, whether or not a scan folder has
		// it, because the branches share the images
		at := slices.IndexFunc(inv.Instances, func(i inventory.Instance) bool { return i.Project == project })
		if at < 0 {
			resourcesError(w, http.StatusNotFound, "no such environment")
			return
		}
		for _, in := range inv.Instances {
			mine[in.Project] = in.Project == project || mainOf(in) != "" && mainOf(in) == mainOf(inv.Instances[at])
		}
	} else {
		repo, ok := s.projectRepo(w, r)
		if !ok {
			return
		}
		for _, wt := range repo.Worktrees {
			if wt.Instance != nil {
				mine[wt.Instance.Project] = true
			}
		}
	}
	var targets []metrics.Target
	branches := []resourceBranch{}
	for _, in := range inv.Instances {
		if !mine[in.Project] {
			continue
		}
		targets = append(targets, resourceTargets(in)...)
		b := resourceBranch{Project: in.Project, Branch: branchLabel(in.Branch), Lane: in.Lane, State: string(in.View.State), Tiles: map[string]string{}}
		for _, sv := range in.Services {
			if sv.Host == nil {
				b.Tiles[sv.Name] = sv.Logo()
			}
		}
		branches = append(branches, b)
	}
	sm := s.sampler()
	sm.Touch(!inv.Docker.Deferred)
	res := sm.Snapshot(targets, rng)
	res.DiskDeferred = inv.Docker.Deferred
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(struct {
		metrics.Resources
		Branches []resourceBranch `json:"branches"`
	}{res, branches}) //nolint:errcheck // client gone
}

// resourceBranch is what the charts know of a branch besides its measures: its colour, the
// state that it has everywhere, and the tile of each of its containers.
type resourceBranch struct {
	Project string            `json:"project"`
	Branch  string            `json:"branch"`
	Lane    int               `json:"lane"`
	State   string            `json:"state"`
	Tiles   map[string]string `json:"tiles"`
}

func resourcesError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": msg}) //nolint:errcheck // client gone
}

// cardInventory decorates a copy. Polling the page never counts as activity.
func (s *Server) cardInventory() (inventory.Inventory, error) {
	inv, err := s.collect()
	if err != nil {
		return inv, err
	}
	inv.Instances = append([]inventory.Instance(nil), inv.Instances...)
	sampler := s.sampler()
	for i := range inv.Instances {
		in := &inv.Instances[i]
		if _, msg := s.idleProblem(in); msg != "" {
			in.Warnings = append(slices.Clip(in.Warnings), msg)
		}
		if n, ok := sampler.Memory(resourceTargets(*in)); ok && inv.Docker.Reachable {
			in.Memory = fmt.Sprintf("%d MiB", (n+(1<<20)-1)>>20)
		}
	}
	return inv, nil
}
