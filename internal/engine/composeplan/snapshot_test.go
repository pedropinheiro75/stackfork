package composeplan

import (
	"bytes"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/state"
)

func TestPreparedSnapshot(t *testing.T) {
	root := t.TempDir()
	m := isolated(t, root, "a")
	api := m["services"].(object)["api"].(object)
	network := m["networks"].(object)["default"].(object)
	encode := func() []byte {
		t.Helper()
		b, err := json.MarshalIndent(m, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return append(b, '\n')
	}
	accept := func() {
		t.Helper()
		plan, err := FromSnapshot(encode(), root, "a", one)
		if err != nil || len(plan.Services) != 1 || plan.Services[0].Budget != one {
			t.Fatal("expected exact guest budget", err)
		}
	}
	reject := func(data []byte, want error) {
		t.Helper()
		p, err := FromSnapshot(data, root, "a", one)
		if !errors.Is(err, want) || p.Project != "" || p.Services != nil {
			t.Fatalf("unexpected admission result %v, want %v", err, want)
		}
	}
	accept()
	network["ipam"] = object{}
	api["command"], api["entrypoint"], api["mem_limit"] = nil, nil, "67108864"
	accept()
	if _, err := FromIsolated(m, root, "a", one); err == nil {
		t.Fatal("changed isolated model policy")
	}
	data := encode()
	reject(nil, ErrUnsupported)
	reject(append(data, '{', '}'), ErrUnsupported)
	reject(bytes.Replace(data, []byte(`"command": null,`), []byte(`"command": null, "command": null,`), 1), ErrUnsupported)
	reject(make([]byte, 1<<20+1), ErrUnsupported)
	for _, field := range []string{"command", "entrypoint"} {
		for _, value := range []any{[]any{}, "", []any{"api"}} {
			api[field] = value
			reject(encode(), ErrUnsupported)
		}
		api[field] = nil
	}
	network["ipam"] = object{"driver": "custom"}
	reject(encode(), ErrUnsupported)
	delete(network, "ipam")
	for _, bad := range []any{"67108863", "67108865", "067108864", "0", "-1048576", "4503599627370496", "18446744073709551616", json.Number("67108864")} {
		api["mem_limit"] = bad
		reject(encode(), ErrBudget)
	}
	api["mem_limit"] = "68157440"
	reject(encode(), ErrCapacity)
}

func TestStableSnapshot(t *testing.T) {
	root := t.TempDir()
	model := isolated(t, root, "a")
	services := model["services"].(object)
	api := services["api"].(object)
	ports := api["ports"].([]any)
	port := ports[0].(object)
	alloc := state.PortAlloc{Service: "api", Target: 18080, Host: 23456}
	encode := func() []byte {
		t.Helper()
		b, err := json.Marshal(model)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	reject := func(b []byte, a state.PortAlloc) {
		t.Helper()
		p, err := FromStableSnapshot(b, root, "a", one, a)
		if err == nil || p.Project != "" || p.Services != nil {
			t.Fatalf("accepted invalid allocation %+v", a)
		}
	}
	reject(encode(), alloc)
	port["published"] = "23456"
	data := encode()
	p, err := FromStableSnapshot(data, root, "a", one, alloc)
	if err != nil || p.Project != model["name"] || len(p.Services) != 1 || p.Services[0].Target != 18080 || p.Services[0].Budget != one {
		t.Fatal("failed to plan stable service", err)
	}
	if _, err := FromSnapshot(data, root, "a", one); err == nil {
		t.Fatal("random profile accepted a published port")
	}
	if _, err := FromStableSnapshot(data, root, "b", one, alloc); !errors.Is(err, ErrIdentity) {
		t.Fatal("wrong branch", err)
	}
	reject(append(bytes.Clone(data), 'x'), alloc)
	reject(bytes.Replace(data, []byte(`"published":"23456"`), []byte(`"published":"23456","published":"23456"`), 1), alloc)
	for _, a := range []state.PortAlloc{
		{Service: "other", Target: 18080, Host: 23456},
		{Service: "api", Target: 18081, Host: 23456},
		{Service: "api", Target: 18080, Host: 23457},
		{Service: "api", Target: 18080 + 65536, Host: 23456},
	} {
		reject(data, a)
	}
	for _, host := range []int{-1, 0, 65536} {
		a := alloc
		a.Host = host
		port["published"] = strconv.Itoa(host)
		reject(encode(), a)
	}
	for _, bad := range []any{nil, 23456, "023456", "+23456", "23456-23457", "23456 "} {
		port["published"] = bad
		reject(encode(), alloc)
	}
	port["published"] = "23456"
	for k, v := range (object{"host_ip": "0.0.0.0", "protocol": "udp", "mode": "host", "target": 18081}) {
		old := port[k]
		port[k] = v
		reject(encode(), alloc)
		port[k] = old
	}
	api["ports"] = []any{port, port}
	reject(encode(), alloc)
	api["ports"] = ports
	services["other"] = isolated(t, root, "a")["services"].(object)["api"]
	double := one
	double.CPU *= 2
	double.Memory *= 2
	double.Tasks *= 2
	if _, err := FromStableSnapshot(encode(), root, "a", double, alloc); !errors.Is(err, ErrUnsupported) {
		t.Fatal("accepted an extra random-port service", err)
	}
	delete(services, "other")
	api["privileged"] = true
	reject(encode(), alloc)
}
