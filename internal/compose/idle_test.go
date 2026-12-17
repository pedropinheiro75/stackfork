package compose

import (
	"strings"
	"testing"
)

func TestIdlePolicy(t *testing.T) {
	for _, tc := range []struct {
		name, snapshot, want string
	}{
		{"short", `{"services":{"web":{"secrets":["sample"]}},"secrets":{"sample":{"environment":"SF_INPUT"}}}`, "manual start"},
		{"long", `{"services":{"web":{},"worker":{"configs":[{"source":"sample","target":"local"}]}},"configs":{"sample":{"environment":"SF_INPUT"}}}`, "manual start"},
		{"no runtime mount", `{"services":{"web":{"build":{"secrets":["sample"]}}},"secrets":{"sample":{"environment":"SF_INPUT"}}}`, ""},
		{"file and unused", `{"services":{"web":{"secrets":[{"source":"static"}]}},"secrets":{"static":{"file":"data"},"sample":{"environment":"SF_INPUT"}}}`, ""},
		{"bad source", `{"services":{"web":{"configs":[{"target":"local"}]}}}`, "cannot check"},
		{"missing definition", `{"services":{"web":{"secrets":["sample"]}}}`, "cannot check"},
		{"malformed", `{"services":{"web":{"configs":"sample"}}}`, "cannot check"},
		{"invalid restart", `{"services":{"web":{"restart":[]}}}`, "cannot check"},
		{"always", `{"services":{"web":{"restart":"always"}}}`, "restart policy"},
		{"ordinary", `{"services":{"web":{"environment":{"KEY":"value"},"restart":"unless-stopped"}}}`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model, err := DecodeJSON([]byte(tc.snapshot))
			if err != nil {
				t.Fatal(err)
			}
			err = CheckIdlePolicy(model)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "sample") || strings.Contains(err.Error(), "SF_INPUT") {
				t.Fatalf("expected %q without input names, got %v", tc.want, err)
			}
		})
	}
}

func TestIdlePolicyAfterPrepare(t *testing.T) {
	// A secret intended for a build can also be mounted at runtime by
	// prepare. Check the same model transformation used by the CLI.
	for _, name := range []string{"npm_token", "sample"} {
		t.Run(name, func(t *testing.T) {
			source, err := DecodeJSON([]byte(`{"services":{"web":{"build":{"context":"."}}}}`))
			if err != nil {
				t.Fatal(err)
			}
			model, err := Isolate(source, t.TempDir(), "sf-a-000", "")
			if err != nil {
				t.Fatal(err)
			}
			if err := CheckIdlePolicy(model); err != nil {
				t.Fatal(err)
			}
			WireSecrets(model, []string{name})
			if err := CheckIdlePolicy(model); err == nil || !strings.Contains(err.Error(), "manual start") || strings.Contains(err.Error(), name) {
				t.Fatalf("expected manual start after runtime grant, got %v", err)
			}
		})
	}
}
