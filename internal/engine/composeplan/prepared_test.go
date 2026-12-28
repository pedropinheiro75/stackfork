package composeplan

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// stableStack applies stable ports to the dependency sample with the same
// functions as prepare, and adds the defaults that Compose renders. The
// host ports are out of order so a positional match cannot pass.
func stableStack(t *testing.T, root string) (object, []state.PortAlloc) {
	t.Helper()
	m := stack(t, root)
	hosts := map[compose.PortRef]int{}
	var ports []state.PortAlloc
	for i, ref := range compose.PublishedPorts(m) {
		host := []int{23458, 23456, 23457}[i]
		hosts[ref] = host
		ports = append(ports, state.PortAlloc{Service: ref.Service, Target: ref.Target, Host: host})
	}
	compose.ApplyPortAllocations(m, hosts)
	m["networks"].(object)["default"].(object)["ipam"] = object{}
	for _, raw := range m["services"].(object) {
		s := raw.(object)
		s["command"], s["entrypoint"], s["mem_limit"] = nil, nil, "67108864"
	}
	return m, ports
}

func saved(t *testing.T, m object) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "compose.json")
	if err := state.WritePrivate(path, m); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func service(m object, name string) object { return m["services"].(object)[name].(object) }

func mapping(m object, name string) object { return service(m, name)["ports"].([]any)[0].(object) }

func refusePrepared(t *testing.T, data []byte, root string, ports []state.PortAlloc, want error) {
	t.Helper()
	if p, err := PlanPrepared(data, root, "sample", three, 7, ports); p != nil || !errors.Is(err, want) {
		t.Fatalf("unexpected plan %v with error %v, want %v", p, err, want)
	}
}

func TestPreparedBindings(t *testing.T) {
	root := t.TempDir()
	m, ports := stableStack(t, root)
	mapping(m, "setup")["target"] = 18081
	ports[1].Target = 18081
	data := saved(t, m)
	image := service(m, "api")["image"].(string)
	want := []Binding{
		{Service{Name: "api", Image: image, Target: 18080, Budget: one}, 23458},
		{Service{Name: "setup", Image: image, Target: 18081, Budget: one}, 23456},
		{Service{Name: "web", Image: image, Target: 18080, Budget: one}, 23457},
	}
	for _, order := range [][]int{{0, 1, 2}, {2, 0, 1}, {1, 2, 0}} {
		input := []state.PortAlloc{ports[order[0]], ports[order[1]], ports[order[2]]}
		before := slices.Clone(input)
		p, err := PlanPrepared(data, root, "sample", three, 7, input)
		if err != nil {
			t.Fatal(order, err)
		}
		if !slices.Equal(input, before) {
			t.Fatal("changed the caller's allocations", input)
		}
		if got := p.Bindings(); !slices.Equal(got, want) {
			t.Fatal(order, got)
		}
		input[0] = state.PortAlloc{}
		p.Bindings()[0] = Binding{}
		if got := p.Bindings(); !slices.Equal(got, want) {
			t.Fatal("shared caller data", got)
		}
	}

	// The narrower entry points keep refusing this project.
	for _, port := range ports {
		if p, err := FromStableSnapshot(data, root, "sample", three, port); err != ErrUnsupported || p.Services != nil {
			t.Fatal("stable profile accepted several services", err)
		}
	}
	if p, err := FromSnapshot(data, root, "sample", three); err != ErrUnsupported || p.Services != nil {
		t.Fatal("random profile accepted stable dependencies", err)
	}
}

func TestPreparedSingleService(t *testing.T) {
	root := t.TempDir()
	m := isolated(t, root, "a")
	mapping(m, "api")["published"] = "23456"
	port := state.PortAlloc{Service: "api", Target: 18080, Host: 23456}
	data := saved(t, m)
	plan, err := FromStableSnapshot(data, root, "a", one, port)
	if err != nil {
		t.Fatal(err)
	}
	p, err := PlanPrepared(data, root, "a", one, 1, []state.PortAlloc{port})
	if err != nil || !reflect.DeepEqual(p.Launch().Plan(), plan) || !slices.Equal(p.Bindings(), []Binding{{plan.Services[0], 23456}}) {
		t.Fatal(p, err)
	}
}

func TestPreparedDependencies(t *testing.T) {
	root := t.TempDir()
	m, ports := stableStack(t, root)
	data, project := saved(t, m), m["name"].(string)
	plan := func(generation uint64) *Launch {
		t.Helper()
		p, err := PlanPrepared(data, root, "sample", three, generation, ports)
		if err != nil {
			t.Fatal(err)
		}
		return p.Launch()
	}
	l := plan(7)
	zero, failed := 0, 1
	api := Observation{Launch: l, Service: "api", State: "running", Health: "healthy"}
	setup := Observation{Launch: l, Service: "setup", State: "exited", ExitCode: &zero}
	for _, tc := range []struct {
		name   string
		target string
		rows   []Observation
		want   []Blocker
	}{
		{"first service", "api", nil, nil},
		{"nothing started", "web", nil, []Blocker{{"api", "missing"}, {"setup", "missing"}}},
		{"job before its service", "setup", nil, []Blocker{{"api", "missing"}}},
		{"job needs no health", "setup", []Observation{{Launch: l, Service: "api", State: "running", Health: "starting"}}, nil},
		{"health unknown", "web", []Observation{{Launch: l, Service: "api", State: "running"}, setup}, []Blocker{{"api", "no health observation"}}},
		{"health starting", "web", []Observation{{Launch: l, Service: "api", State: "running", Health: "starting"}, setup}, []Blocker{{"api", "starting"}}},
		{"unhealthy", "web", []Observation{{Launch: l, Service: "api", State: "running", Health: "unhealthy"}, setup}, []Blocker{{"api", "unhealthy"}}},
		{"job running", "web", []Observation{api, {Launch: l, Service: "setup", State: "running"}}, []Blocker{{"setup", "running"}}},
		{"job stopped", "web", []Observation{api, {Launch: l, Service: "setup", State: "stopped"}}, []Blocker{{"setup", "stopped"}}},
		{"job failed", "web", []Observation{api, {Launch: l, Service: "setup", State: "exited", ExitCode: &failed}}, []Blocker{{"setup", "failed"}}},
		{"ready", "web", []Observation{setup, api}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := l.Check(project, 7, tc.target, tc.rows)
			if err != nil || got.Ready != (tc.want == nil) || !slices.Equal(got.Blocked, tc.want) {
				t.Fatal(got, err)
			}
		})
	}

	// Neither another generation nor another plan of the same generation
	// can supply observations for this launch.
	if d, err := l.Check(project, 8, "web", []Observation{api, setup}); err != ErrObservation || d.Ready {
		t.Fatal("wrong generation", d, err)
	}
	for _, other := range []*Launch{plan(6), plan(7)} {
		stale := api
		stale.Launch = other
		if d, err := l.Check(project, 7, "web", []Observation{stale, setup}); err != ErrObservation || d.Ready {
			t.Fatal("foreign observation", d, err)
		}
	}
}

func TestPreparedAllocations(t *testing.T) {
	root := t.TempDir()
	m, ports := stableStack(t, root)
	data := saved(t, m)
	if _, err := PlanPrepared(data, root, "sample", three, 7, ports); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		edit func([]state.PortAlloc) []state.PortAlloc
	}{
		{"none", func(p []state.PortAlloc) []state.PortAlloc { return nil }},
		{"missing", func(p []state.PortAlloc) []state.PortAlloc { return p[:2] }},
		{"extra service", func(p []state.PortAlloc) []state.PortAlloc {
			return append(p, state.PortAlloc{Service: "ghost", Target: 18080, Host: 23459})
		}},
		{"extra target", func(p []state.PortAlloc) []state.PortAlloc {
			return append(p, state.PortAlloc{Service: "api", Target: 18081, Host: 23459})
		}},
		{"repeated", func(p []state.PortAlloc) []state.PortAlloc { return append(p, p[0]) }},
		{"repeated instead of another", func(p []state.PortAlloc) []state.PortAlloc { p[2] = p[0]; return p }},
		{"unknown service", func(p []state.PortAlloc) []state.PortAlloc { p[0].Service = "ghost"; return p }},
		{"stale host", func(p []state.PortAlloc) []state.PortAlloc { p[0].Host = 23459; return p }},
		{"swapped hosts", func(p []state.PortAlloc) []state.PortAlloc { p[0].Host, p[1].Host = p[1].Host, p[0].Host; return p }},
		{"shared host", func(p []state.PortAlloc) []state.PortAlloc { p[1].Host = p[0].Host; return p }},
		{"stale target", func(p []state.PortAlloc) []state.PortAlloc { p[0].Target = 18081; return p }},
		{"wrapped target", func(p []state.PortAlloc) []state.PortAlloc { p[0].Target += 1 << 16; return p }},
		{"wrapped host", func(p []state.PortAlloc) []state.PortAlloc { p[0].Host += 1 << 16; return p }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusePrepared(t, data, root, tc.edit(slices.Clone(ports)), ErrUnsupported)
		})
	}
}

// Here the snapshot and the manifest agree on an invalid mapping.
func TestPreparedInvalidPorts(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		name      string
		published any
		host      int
	}{
		{"shared with setup", "23456", 23456},
		{"zero", "0", 0},
		{"negative", "-1", -1},
		{"too high", "65536", 65536},
		{"wrapped", "88992", 88992},
		{"typed number", 23458, 23458},
		{"leading zero", "023458", 23458},
		{"range", "23458-23459", 23458},
		{"empty", "", 23458},
		{"null", nil, 23458},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, ports := stableStack(t, root)
			mapping(m, "api")["published"] = tc.published
			ports[0].Host = tc.host
			refusePrepared(t, saved(t, m), root, ports, ErrUnsupported)
		})
	}
	for _, target := range []int{0, -1, 1 << 16, 18080 + 1<<16} {
		m, ports := stableStack(t, root)
		mapping(m, "api")["target"] = target
		ports[0].Target = target
		refusePrepared(t, saved(t, m), root, ports, ErrUnsupported)
	}
	// A service without a stable port must not reduce the plan to the rest.
	m, ports := stableStack(t, root)
	delete(mapping(m, "web"), "published")
	refusePrepared(t, saved(t, m), root, ports[:2], ErrUnsupported)
	refusePrepared(t, saved(t, m), root, ports, ErrUnsupported)
}

func TestPreparedInvalidModel(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		name string
		want error
		edit func(object)
	}{
		{"project name", ErrIdentity, func(m object) { m["name"] = "other" }},
		{"root label", ErrIdentity, func(m object) { service(m, "web")["labels"] = object{} }},
		{"top-level field", ErrUnsupported, func(m object) { m["volumes"] = object{} }},
		{"custom network", ErrUnsupported, func(m object) {
			m["networks"].(object)["default"].(object)["ipam"] = object{"driver": "custom"}
		}},
		{"null service", ErrUnsupported, func(m object) { m["services"].(object)["web"] = nil }},
		{"service field", ErrUnsupported, func(m object) { service(m, "web")["privileged"] = true }},
		{"health check", ErrUnsupported, func(m object) { service(m, "api")["healthcheck"] = object{"test": []any{"CMD", "true"}} }},
		{"command", ErrUnsupported, func(m object) { service(m, "setup")["command"] = []any{} }},
		{"no mapping", ErrUnsupported, func(m object) { service(m, "web")["ports"] = []any{} }},
		{"two mappings", ErrUnsupported, func(m object) {
			service(m, "web")["ports"] = []any{mapping(m, "web"), mapping(m, "web")}
		}},
		{"public address", ErrUnsupported, func(m object) { mapping(m, "web")["host_ip"] = "0.0.0.0" }},
		{"host mode", ErrUnsupported, func(m object) { mapping(m, "web")["mode"] = "host" }},
		{"udp", ErrUnsupported, func(m object) { mapping(m, "web")["protocol"] = "udp" }},
		{"mapping field", ErrUnsupported, func(m object) { mapping(m, "web")["name"] = "http" }},
		{"no memory limit", ErrBudget, func(m object) { service(m, "web")["mem_limit"] = "0" }},
		{"cycle", ErrUnsupported, func(m object) { service(m, "api")["depends_on"] = object{"web": edge("service_started")} }},
		{"self", ErrUnsupported, func(m object) { service(m, "api")["depends_on"] = object{"api": edge("service_started")} }},
		{"missing dependency", ErrUnsupported, func(m object) { service(m, "api")["depends_on"] = object{"ghost": edge("service_started")} }},
		{"unknown condition", ErrUnsupported, func(m object) { service(m, "setup")["depends_on"] = object{"api": edge("ready")} }},
		{"optional dependency", ErrUnsupported, func(m object) {
			service(m, "setup")["depends_on"] = object{"api": object{"condition": "service_started", "required": false}}
		}},
		{"null dependencies", ErrUnsupported, func(m object) { service(m, "setup")["depends_on"] = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, ports := stableStack(t, root)
			tc.edit(m)
			refusePrepared(t, saved(t, m), root, ports, tc.want)
		})
	}
}

func TestPreparedInvalidInput(t *testing.T) {
	root := t.TempDir()
	m, ports := stableStack(t, root)
	data := saved(t, m)
	published := []byte(`"published": "23458"`)
	if bytes.Count(data, published) != 1 {
		t.Fatal("unexpected snapshot format")
	}
	for name, bad := range map[string][]byte{
		"empty":         nil,
		"null":          []byte("null"),
		"array":         []byte("[]"),
		"truncated":     data[:len(data)/2],
		"trailing":      append(bytes.Clone(data), '{', '}'),
		"too large":     append(bytes.Clone(data), bytes.Repeat([]byte{' '}, 1<<20)...),
		"duplicate key": bytes.Replace(data, published, []byte(`"published": "23459", "published": "23458"`), 1),
		"escaped key":   bytes.Replace(data, published, []byte(`"publi\u0073hed": "23458"`), 1),
	} {
		t.Run(name, func(t *testing.T) {
			refusePrepared(t, bad, root, ports, ErrUnsupported)
			refusePrepared(t, bad, root, nil, ErrUnsupported)
		})
	}

	for _, tc := range []struct {
		name, branch string
		generation   uint64
		edit         func(*guest.Budget)
		want         error
	}{
		{"branch", "other", 7, func(*guest.Budget) {}, ErrIdentity},
		{"empty branch", "", 7, func(*guest.Budget) {}, ErrIdentity},
		{"generation", "sample", 0, func(*guest.Budget) {}, ErrIdentity},
		{"CPU", "sample", 7, func(b *guest.Budget) { b.CPU-- }, ErrCapacity},
		{"memory", "sample", 7, func(b *guest.Budget) { b.Memory-- }, ErrCapacity},
		{"tasks", "sample", 7, func(b *guest.Budget) { b.Tasks-- }, ErrCapacity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			budget := three
			tc.edit(&budget)
			if p, err := PlanPrepared(data, root, tc.branch, budget, tc.generation, ports); p != nil || err != tc.want {
				t.Fatal(p, err)
			}
		})
	}
	if p, err := PlanPrepared(data, t.TempDir(), "sample", three, 7, ports); p != nil || err != ErrIdentity {
		t.Fatal("another checkout", p, err)
	}
}
