package composeplan

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/identity"
)

var one = guest.Budget{CPU: 500, Memory: 64 << 20, Tasks: 32}

func isolated(t *testing.T, root, branch string) object {
	t.Helper()
	data, err := os.ReadFile("testdata/rendered.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := compose.DecodeJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	project, err := identity.ProjectName(root, branch)
	if err != nil {
		t.Fatal(err)
	}
	value, err := compose.Isolate(raw, root, project, "")
	if err != nil {
		t.Fatal(err)
	}
	return value.(object)
}

func TestIsolated(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sample$root")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	model := isolated(t, root, "a")
	plan, err := FromIsolated(model, root, "a", one)
	if err != nil {
		t.Fatal(err)
	}
	want := Service{Name: "api", Image: "local.invalid/api@sha256:0e223e6fb24d912a2805cf1a2837cb2d4e9ff9801095d3f1d24f147e1608ab5c", Target: 18080, Budget: one}
	if plan.Project != model["name"] || !reflect.DeepEqual(plan.Services, []Service{want}) {
		t.Fatal(plan)
	}
	if _, err := FromIsolated(model, root, "b", one); !errors.Is(err, ErrIdentity) {
		t.Fatal("wrong branch", err)
	}
	other, err := FromIsolated(isolated(t, root, "b"), root, "b", one)
	if err != nil || other.Project == plan.Project {
		t.Fatal(other, err)
	}
	services := model["services"].(object)
	api := services["api"].(object)
	services["z"] = api
	services["a"] = api
	total := guest.Budget{CPU: 1500, Memory: 192 << 20, Tasks: 96}
	got, err := FromIsolated(model, root, "a", total)
	if err != nil || len(got.Services) != 3 || got.Services[0].Name != "a" || got.Services[1] != want || got.Services[2].Name != "z" {
		t.Fatal(got, err)
	}
	for _, reduce := range []func(*guest.Budget){func(b *guest.Budget) { b.CPU-- }, func(b *guest.Budget) { b.Memory-- }, func(b *guest.Budget) { b.Tasks-- }} {
		b := total
		reduce(&b)
		if p, err := FromIsolated(model, root, "a", b); !errors.Is(err, ErrCapacity) || p.Services != nil || p.Project != "" {
			t.Fatal("partial project", p, err)
		}
	}
	api["image"] = "changed"
	if got.Services[1] != want {
		t.Fatal("plan retained caller input")
	}
}

func TestRejected(t *testing.T) {
	root := t.TempDir()
	for _, tc := range []struct {
		name string
		edit func(object, object, object)
	}{
		{"network", func(m, s, p object) { m["networks"].(object)["default"].(object)["external"] = true }},
		{"volume", func(m, s, p object) { m["volumes"] = nil }},
		{"extra service", func(m, s, p object) { m["services"].(object)["API"] = s }},
		{"empty", func(m, s, p object) { m["services"] = object{} }},
		{"too many", func(m, s, p object) {
			for i := range 16 {
				m["services"].(object)[fmt.Sprintf("app%d", i)] = s
			}
		}},
		{"labels", func(m, s, p object) { s["labels"].(object)[identity.LabelRoot] = "another" }},
		{"missing key", func(m, s, p object) { delete(s, "cpus"); s["build"] = nil }},
		{"alias", func(m, s, p object) { s["networks"] = object{"default": object{"aliases": []any{"db"}}} }},
		{"image", func(m, s, p object) { s["image"] = "local.invalid/api:latest" }},
		{"short digest", func(m, s, p object) { s["image"] = "a/b@sha256:123" }},
		{"read_write", func(m, s, p object) { s["read_only"] = false }},
		{"empty port", func(m, s, p object) { s["ports"] = []any{nil} }},
		{"duplicate port", func(m, s, p object) { s["ports"] = []any{p, p} }},
		{"host port", func(m, s, p object) { p["published"] = "1234" }},
		{"public", func(m, s, p object) { p["host_ip"] = "0.0.0.0" }},
		{"udp", func(m, s, p object) { p["protocol"] = "udp" }},
		{"overflow", func(m, s, p object) { p["target"] = json.Number("65536") }},
		{"typed port", func(m, s, p object) { p["target"] = "80" }},
		{"zero port", func(m, s, p object) { p["target"] = json.Number("0") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := isolated(t, root, "a")
			s := m["services"].(object)["api"].(object)
			tc.edit(m, s, s["ports"].([]any)[0].(object))
			if p, err := FromIsolated(m, root, "a", one); err == nil || p.Services != nil || p.Project != "" {
				t.Fatal(p, err)
			}
		})
	}
	for _, field := range []string{"privileged", "cap_add", "devices", "volumes", "build", "secrets", "command", "entrypoint", "environment", "depends_on", "profiles", "healthcheck", "restart", "network_mode", "unknown"} {
		m := isolated(t, root, "a")
		m["services"].(object)["api"].(object)[field] = "synthetic-private-input"
		if _, err := FromIsolated(m, root, "a", one); !errors.Is(err, ErrUnsupported) || strings.Contains(err.Error(), "synthetic-private-input") {
			t.Fatal(field, err)
		}
	}
}

func TestLimits(t *testing.T) {
	for raw, want := range map[string]uint64{"1": 1000, "0.01": 10, "0.5": 500, "1.007": 1007, "1.23": 1230} {
		b, ok := limits(object{"cpus": json.Number(raw), "mem_limit": "1m", "pids_limit": json.Number("1")})
		if !ok || b.CPU != want {
			t.Fatal(raw, b, ok)
		}
	}
	for key, bad := range map[string][]any{
		"cpus":       {nil, "1", json.Number("0.009"), json.Number("-1"), json.Number("2.0001"), json.Number("1e6"), json.Number("999999999999999999999")},
		"mem_limit":  {"0m", "4294967296m", "-1m", "1.5m", "1", nil},
		"pids_limit": {nil, json.Number("0"), json.Number("-1"), json.Number("1.2"), json.Number("2147483648")},
	} {
		for _, v := range bad {
			m := object{"cpus": json.Number("1"), "mem_limit": "1m", "pids_limit": json.Number("1")}
			m[key] = v
			if _, ok := limits(m); ok {
				t.Fatal(key, v)
			}
		}
	}
}
