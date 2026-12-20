package composeplan

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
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
