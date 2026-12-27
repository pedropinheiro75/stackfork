package prune

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
)

func TestParseDuration(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"7d": 168 * time.Hour, "48h": 48 * time.Hour, "2w": 336 * time.Hour, "90m": 90 * time.Minute,
	} {
		if got, err := ParseDuration(in); err != nil || got != want {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "abc", "-1d", "0d", "-5h", "7", "d"} {
		if _, err := ParseDuration(bad); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestSelect(t *testing.T) {
	now := time.Now()
	old := now.Add(-10 * 24 * time.Hour)
	all := []Candidate{
		{Project: "run", Running: true, LastActivity: now},
		{Project: "stop", LastActivity: old},
		{Project: "orph", Orphaned: true, LastActivity: now},
		{Project: "orphrun", Orphaned: true, Running: true, LastActivity: now},
		{Project: "unk"},
	}
	names := func(cs []Candidate) (s string) {
		for _, c := range cs {
			s += c.Project + " "
		}
		return
	}
	for _, c := range []struct {
		s     Scopes
		older time.Duration
		want  string
	}{
		{Scopes{Orphaned: true}, 0, "orph "},
		{Scopes{Stopped: true}, 0, "stop orph unk "},
		{Scopes{All: true}, 0, "run stop orph orphrun unk "},
		{Scopes{Stopped: true}, 7 * 24 * time.Hour, "stop "},
		{Scopes{All: true}, 7 * 24 * time.Hour, "stop "},
		{Scopes{}, 0, ""},
	} {
		if got := names(Select(all, c.s, c.older, now)); got != c.want {
			t.Errorf("%+v %v: got %q want %q", c.s, c.older, got, c.want)
		}
	}
}

func TestOwnership(t *testing.T) {
	cs := []Container{
		{ID: "a", Labels: map[string]string{"io.stackfork.root": "/r", composeProjectLabel: "p"}},
		{ID: "b", Labels: map[string]string{identity.LegacyLabelRoot: "/r", composeProjectLabel: "p"}},
		{ID: "c", Labels: map[string]string{composeProjectLabel: "p"}},                             // no stackfork label
		{ID: "d", Labels: map[string]string{"io.stackfork.root": "/r", composeProjectLabel: "p2"}}, // other project
		{ID: "e", Labels: map[string]string{"io.stackfork.root": "/r", composeProjectLabel: "p-x"}},
	}
	got := ownedContainers(cs, "p")
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("%+v", got)
	}
}

// A leftover or running one-off `compose run` container carries the project
// label, so pruning an instance removes it with the rest.
func TestOneOffContainersAreOwned(t *testing.T) {
	cs := []Container{
		{ID: "svc", Labels: map[string]string{"io.stackfork.root": "/r", composeProjectLabel: "p"}},
		{ID: "run", Labels: map[string]string{"io.stackfork.root": "/r", composeProjectLabel: "p", "com.docker.compose.oneoff": "True"}},
	}
	if got := ownedContainers(cs, "p"); len(got) != 2 || got[1].ID != "run" {
		t.Fatalf("%+v", got)
	}
}

func TestIdleSleepIsNotManualStop(t *testing.T) {
	c := []Candidate{{Project: "sf-sleep", Sleeping: true}, {Project: "sf-pending", IdlePending: true}, {Project: "sf-off"}}
	if got := Select(c, Scopes{Stopped: true}, 0, time.Now()); len(got) != 1 || got[0].Project != "sf-off" {
		t.Fatalf("unexpected prune: %v", got)
	}
}

// A page counts with what the inventory knows, and the command with what Docker lists: both
// select the same environments.
func TestKnownSelectsWhatThePlanDoes(t *testing.T) {
	now := time.Now()
	var inv inventory.Inventory
	var l Listings
	add := func(project, state string, runs, sleeping, pending bool) {
		inv.Instances = append(inv.Instances, inventory.Instance{Project: project, State: state, Root: "/r/" + project, Branch: "b", Runs: runs, Sleeping: sleeping, IdlePending: pending})
		where := "exited"
		if runs {
			where = "running"
		}
		l.Containers = append(l.Containers, Container{ID: "c-" + project, State: where, Labels: map[string]string{identity.LabelRoot: "/r", composeProjectLabel: project}})
	}
	add("sf-up", inventory.StateRunning, true, false, false)
	add("sf-down", inventory.StateStopped, false, false, false)
	add("sf-sleeps", inventory.StateStopped, false, true, false)
	add("sf-wakes", inventory.StateStopped, false, false, true)
	add("sf-gone", inventory.StateMissingCheckout, false, false, false)
	add("sf-no-branch", inventory.StateMissingBranch, false, false, false)
	add("sf-gone-up", inventory.StateMissingCheckout, true, false, false)
	add("sf-unreadable", inventory.StateUnknown, false, false, false)
	add("idv-old", inventory.StateStopped, false, false, false)
	add("sf-app", inventory.StateRunning, false, false, false)
	inv.Instances[len(inv.Instances)-1].AppRuns = true // nothing in Docker
	names := func(cs []Candidate) (out []string) {
		for _, c := range cs {
			out = append(out, c.Project)
		}
		return out
	}
	base, legacy := t.TempDir(), t.TempDir()
	for dir, services := range map[string]string{
		filepath.Join(base, "sf-up"):     `"web": {"image": "sf-up-web:dev"}, "job": {"image": "sf-up-job:dev"}, "db": {"image": "postgres:17"}`,
		filepath.Join(legacy, "idv-old"): `"web": {"image": "idv-old-web:dev"}`,
	} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(`{"services": {`+services+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l.Images = []Image{{Ref: "sf-up-web:dev"}, {Ref: "sf-up-old:dev"}, {Ref: "postgres:17"}, {Ref: "idv-old-web:dev"}} // nobody built the job yet
	known, plan := Known(inv, base, legacy), BuildPlan(inv, base, legacy, l, now)
	for i, want := range map[int]string{0: "[sf-up-job:dev sf-up-web:dev] [sf-up-web:dev]", 1: "[] []", 7: "[idv-old-web:dev] [idv-old-web:dev]"} {
		if got := fmt.Sprint(known[i].Images, plan.Candidates[i].Images); got != want {
			t.Errorf("%s: %s, want %s", known[i].Project, got, want)
		}
	}
	for i, want := range map[int]string{0: filepath.Join(base, "sf-up"), 7: filepath.Join(legacy, "idv-old")} {
		if known[i].StateDir != want || plan.Candidates[i].StateDir != want {
			t.Error(known[i].StateDir, plan.Candidates[i].StateDir)
		}
	}
	for _, c := range []struct {
		scope Scopes
		want  string
	}{
		{Scopes{Stopped: true}, "sf-down sf-gone sf-no-branch idv-old"},
		{Scopes{Orphaned: true}, "sf-gone sf-no-branch"},
		{Scopes{All: true}, "sf-up sf-down sf-sleeps sf-wakes sf-gone sf-no-branch sf-gone-up idv-old sf-app"},
	} {
		page, command := strings.Join(names(Select(known, c.scope, 0, now)), " "), strings.Join(names(Select(plan.Candidates, c.scope, 0, now)), " ")
		if page != c.want || command != c.want {
			t.Errorf("%+v: the page has %q, the command %q, want %q", c.scope, page, command, c.want)
		}
	}
	// what Docker lists now is newer than the inventory
	l.Containers[0].State = "exited"
	if got := names(Select(BuildPlan(inv, t.TempDir(), t.TempDir(), l, now).Candidates, Scopes{Stopped: true}, 0, now)); got[0] != "sf-up" {
		t.Error(got)
	}
}
