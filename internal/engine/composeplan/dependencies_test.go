package composeplan

import (
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
)

var three = guest.Budget{CPU: 1500, Memory: 192 << 20, Tasks: 96}

func edge(condition string) object { return object{"condition": condition, "required": true} }

func stack(t *testing.T, root string) object {
	t.Helper()
	data, err := os.ReadFile("testdata/dependencies/rendered.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := compose.DecodeJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	project, err := identity.ProjectName(root, "sample")
	if err != nil {
		t.Fatal(err)
	}
	model, err := compose.Isolate(raw, root, project, "")
	if err != nil {
		t.Fatal(err)
	}
	return model.(object)
}

func TestLaunchDependencies(t *testing.T) {
	root := t.TempDir()
	model := stack(t, root)
	services := model["services"].(object)
	project := model["name"].(string)
	if _, err := FromIsolated(model, root, "sample", three); err != ErrUnsupported {
		t.Fatal("lost conditions", err)
	}
	if jobs := lifecycle.OneShotServices(services); !reflect.DeepEqual(jobs, map[string]bool{"setup": true}) {
		t.Fatal(jobs)
	}
	l, err := PlanLaunch(model, root, "sample", three, 7)
	if err != nil {
		t.Fatal(err)
	}
	delete(services["web"].(object), "depends_on")
	plan := l.Plan()
	plan.Services[0].Name = "changed"
	if l.Plan().Services[0].Name != "api" {
		t.Fatal("shared caller data")
	}
	zero, failed := 0, 17
	api := Observation{Launch: l, Service: "api", State: "running", Health: "healthy"}
	job := Observation{Launch: l, Service: "setup", State: "exited", ExitCode: &zero}
	check := func(target string, rows []Observation, want ...Blocker) {
		t.Helper()
		result, err := l.Check(project, 7, target, rows)
		if err != nil || result.Ready != (len(want) == 0) || !reflect.DeepEqual(result.Blocked, want) {
			t.Fatal(target, result, err)
		}
	}
	check("api", nil)
	check("web", nil, Blocker{"api", "missing"}, Blocker{"setup", "missing"})
	check("web", []Observation{job, api})
	for _, health := range []string{"", "starting", "unhealthy"} {
		changed := api
		changed.Health = health
		check("setup", []Observation{changed})
		reason := health
		if reason == "" {
			reason = "no health observation"
		}
		check("web", []Observation{job, changed}, Blocker{"api", reason})
	}
	check("web", []Observation{api, {Launch: l, Service: "setup", State: "running"}}, Blocker{"setup", "running"})
	check("web", []Observation{api, {Launch: l, Service: "setup", State: "stopped"}}, Blocker{"setup", "stopped"})
	job.ExitCode = &failed
	check("web", []Observation{api, job}, Blocker{"setup", "failed"})
	check("setup", []Observation{{Launch: l, Service: "api", State: "exited", ExitCode: &zero}}, Blocker{"api", "exited"})
}

func TestLaunchInvalidObservations(t *testing.T) {
	root := t.TempDir()
	m := stack(t, root)
	project := m["name"].(string)
	newLaunch := func(gen uint64) *Launch {
		l, err := PlanLaunch(m, root, "sample", three, gen)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := newLaunch(5)
	refused := func(project string, gen uint64, target string, rows ...Observation) {
		t.Helper()
		r, err := l.Check(project, gen, target, rows)
		if !errors.Is(err, ErrObservation) || r.Ready || r.Blocked != nil {
			t.Fatal(r, err)
		}
	}
	refused("other", 5, "api")
	refused(project, 4, "api")
	refused(project, 5, "unknown")
	row := Observation{Launch: l, Service: "api", State: "running"}
	refused(project, 5, "setup", row, row)
	bad := 256
	for _, r := range []Observation{
		{}, {Launch: newLaunch(5), Service: "api", State: "running"}, {Launch: newLaunch(4), Service: "api", State: "running"},
		{Launch: l, Service: "ghost", State: "running"}, {Launch: l, Service: "api", State: "other"},
		{Launch: l, Service: "api", State: "running", Health: "private"},
		{Launch: l, Service: "api", State: "running", ExitCode: &bad},
		{Launch: l, Service: "api", State: "exited"}, {Launch: l, Service: "api", State: "exited", ExitCode: &bad},
		{Launch: l, Service: "api", State: "stopped", Health: "healthy"},
	} {
		refused(project, 5, "api", r)
	}
}

func TestLaunchInvalidGraph(t *testing.T) {
	root := t.TempDir()
	for _, bad := range []any{nil, []any{"api"}, object{}, object{"api": nil},
		object{"api": edge("private")}, object{"api": object{"condition": "service_started", "required": false}},
		object{"api": object{"condition": "service_started", "required": true, "restart": true}},
		object{"setup": edge("service_started")}, object{"web": edge("service_started")}, object{"missing": edge("service_started")},
	} {
		m := stack(t, root)
		m["services"].(object)["setup"].(object)["depends_on"] = bad
		if l, err := PlanLaunch(m, root, "sample", three, 4); err != ErrUnsupported || l != nil {
			t.Fatal(bad, l, err)
		}
	}
	m := stack(t, root)
	if l, err := PlanLaunch(m, root, "sample", three, 0); l != nil || err != ErrIdentity {
		t.Fatal(l, err)
	}
	if l, err := PlanLaunch(m, root, "sample", one, 4); l != nil || err != ErrCapacity {
		t.Fatal(l, err)
	}
	if l, err := PlanLaunch(m, root, "other", three, 4); l != nil || err != ErrIdentity {
		t.Fatal(l, err)
	}
}

func TestLaunchExtraFields(t *testing.T) {
	root := t.TempDir()
	for _, change := range []func(object){
		func(m object) { m["extra"] = true },
		func(m object) { m["services"].(object)["api"] = nil },
		func(m object) { m["services"].(object)["setup"].(object)["privileged"] = true },
		func(m object) {
			s := m["services"].(object)["setup"].(object)
			delete(s, "read_only")
			s["privileged"] = true
		},
		func(m object) {
			m["services"].(object)["setup"].(object)["depends_on"] = object{"api": edge("service_started"), "web": edge("service_started"), "setup": edge("service_started")}
		},
	} {
		m := stack(t, root)
		change(m)
		if l, err := PlanLaunch(m, root, "sample", three, 7); err != ErrUnsupported || l != nil {
			t.Fatal("accepted invalid model", err)
		}
	}
}
