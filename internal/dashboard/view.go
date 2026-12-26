package dashboard

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
)

// inventory.Decide chooses the state and the actions of a branch. This file
// gives it what only a running dashboard knows (what Docker said before it
// went silent, a sleep or a wake that failed, what it does to the branch now)
// and shows the answer.

// sighting is what Docker last said of a branch, and when.
type sighting struct {
	at time.Time
	up bool
}

// sightings replaces the old ones after every answer from Docker. An
// inventory without one keeps them: they are what is left to show. So does a
// branch whose services were not read, such as one whose checkout is gone.
func sightings(old map[string]sighting, inv inventory.Inventory, now time.Time) map[string]sighting {
	if !inv.Docker.Reachable {
		return old
	}
	seen := make(map[string]sighting, len(inv.Instances))
	for _, in := range inv.Instances {
		if up := isRunningState(in.State); up || in.State == inventory.StateStopped {
			seen[in.Project] = sighting{at: now, up: up}
		} else if last, ok := old[in.Project]; ok {
			seen[in.Project] = last
		}
	}
	return seen
}

// decide returns the branches with their views. It is a copy: every request
// shares the cached slice.
func (s *Server) decide(inv inventory.Inventory, now time.Time) []inventory.Instance {
	out := slices.Clone(inv.Instances)
	for i := range out {
		out[i].View = s.view(out[i], inv.Docker, now)
	}
	return out
}

// view is the decision about one branch.
func (s *Server) view(in inventory.Instance, docker inventory.DockerStatus, now time.Time) inventory.View {
	seen := s.cache.sighting(in.Project)
	problem, _ := s.idleProblem(&in)
	word, _ := s.doing.Load(in.Project)
	doing, _ := word.(string)
	return inventory.Decide(in, inventory.Facts{Docker: docker, Now: now, Seen: seen.at, SeenRunning: seen.up, IdleProblem: problem, Doing: doing})
}

// viewChip is the state of a branch. project.js builds it from the same View.
func viewChip(v inventory.View) chipView {
	return chipView{Class: v.Tone, Glyph: v.Glyph, Label: v.Label, Title: v.Detail}
}

// rowChip is viewChip for a row with no space for the reason and the problem:
// they are its title. project.js does the same.
func rowChip(v inventory.View) chipView {
	c := viewChip(v)
	parts := []string{cmp.Or(v.Detail, v.Reason), v.Problem}
	c.Title = strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " \u00b7 ")
	return c
}

// viewStates is the order in which a repository says what its branches do: what
// runs, what needs a look, what sleeps.
var viewStates = []struct{ state, word string }{
	{inventory.StateRunning, "running"},
	{inventory.StatePartial, "partial"},
	{inventory.ViewStarting, "starting"},
	{inventory.ViewChanging, "changing state"},
	{inventory.ViewUnconfirmed, "not confirmed"},
	{inventory.StateUnknown, "unknown"},
	{inventory.ViewSleeping, "sleeping"},
}

// stateCounts is one chip per state that views have: "2 running", "1 partial".
// It is empty when all of them are stopped or their checkout is gone.
func stateCounts(views []inventory.View) []chipView {
	var out []chipView
	for _, st := range viewStates {
		n, c := 0, chipView{}
		for _, v := range views {
			if v.State == st.state {
				n++
				c = chipView{Class: v.Tone, Glyph: v.Glyph}
			}
		}
		if n > 0 {
			c.Label = fmt.Sprintf("%d %s", n, st.word)
			out = append(out, c)
		}
	}
	return out
}
