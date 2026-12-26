package cli

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// TestListTableAndJSON covers task 1.4: `list` and `list --json` on top of
// the shared inventory, for a prepared-but-not-started instance (no docker
// daemon needed, same fake docker as the other CLI tests).
func TestListTableAndJSON(t *testing.T) {
	installFakeDocker(t)
	root := initRepo(t)
	composePath := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(composePath, []byte(fixtureCompose), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(t.TempDir(), "state")
	legacyStateDir := filepath.Join(t.TempDir(), "legacy-state")

	m := preparedManifest(t, root, stateDir, legacyStateDir, "-f", composePath)

	out, stderr, code := runCLI(t, "--state-dir", stateDir, "--legacy-state-dir", legacyStateDir, "list")
	if code != 0 {
		t.Fatalf("list failed: code=%d stderr=%s", code, stderr)
	}
	if !strings.Contains(out, m.Project) || !strings.Contains(out, "stopped") {
		t.Fatalf("expected table to mention project and stopped state, got:\n%s", out)
	}

	jsonOut, stderr, code := runCLI(t, "--state-dir", stateDir, "--legacy-state-dir", legacyStateDir, "list", "--json")
	if code != 0 {
		t.Fatalf("list --json failed: code=%d stderr=%s", code, stderr)
	}
	var inv struct {
		Version   string `json:"version"`
		Instances []struct {
			Project string `json:"project"`
			State   string `json:"state"`
		} `json:"instances"`
	}
	if err := json.Unmarshal([]byte(jsonOut), &inv); err != nil {
		t.Fatalf("list --json output not JSON: %v\n%s", err, jsonOut)
	}
	if len(inv.Instances) != 1 || inv.Instances[0].Project != m.Project {
		t.Fatalf("expected one instance %q, got %+v", m.Project, inv.Instances)
	}
	if inv.Instances[0].State != "stopped" {
		t.Fatalf("expected stopped state, got %q", inv.Instances[0].State)
	}
}

// Without an answer from Docker, list, open and env say so. None of them calls
// the instance stopped or asks for an up that cannot work.
func TestListOpenAndEnvSayThatDockerIsSilent(t *testing.T) {
	installFakeDocker(t)
	root := initRepo(t)
	composePath := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(composePath, []byte(fixtureCompose), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir, legacyStateDir := filepath.Join(t.TempDir(), "state"), filepath.Join(t.TempDir(), "legacy-state")
	m := preparedManifest(t, root, stateDir, legacyStateDir, "-f", composePath)
	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\necho 'Cannot connect to the Docker daemon' >&2\nexit 1\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	base := []string{"--root", root, "--state-dir", stateDir, "--legacy-state-dir", legacyStateDir}
	out, stderr, code := runCLI(t, append(base, "list")...)
	if code != 0 || !strings.Contains(out, "unknown (Docker does not answer)") || !strings.HasSuffix(out, "shows as unknown.\n") {
		t.Errorf("list: code=%d stderr=%s\n%s", code, stderr, out)
	}
	for _, command := range []string{"open", "env"} {
		out, stderr, code := runCLI(t, append(base, command)...)
		if code == 0 || !strings.Contains(stderr, "Docker does not answer") || strings.Contains(stderr, "stackfork up") {
			t.Errorf("%s: code=%d stdout=%s stderr=%s", command, code, out, stderr)
		}
	}
	m.Stopped = true // a recorded stop is known without Docker, but an up still needs it
	if err := state.WritePrivate(filepath.Join(stateDir, m.Project, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := runCLI(t, append(base, "open")...); code == 0 || !strings.Contains(stderr, "instance is stopped, not running, and Docker does not answer. Start Docker, then run `stackfork up`") {
		t.Errorf("open after a stop: code=%d stderr=%s", code, stderr)
	}
}

// Without Docker, open gives only an address that answers outside a container.
func TestOpenWithoutDockerNeedsAnAppThatAnswers(t *testing.T) {
	installFakeDocker(t)
	root := initRepo(t)
	composePath := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(composePath, []byte("services:\n  nginx:\n    image: nginx:1.27\n    ports: ['80:80']\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir, legacyStateDir := filepath.Join(t.TempDir(), "state"), filepath.Join(t.TempDir(), "legacy-state")
	m := preparedManifest(t, root, stateDir, legacyStateDir, "-f", composePath)
	m.WantRunning, m.Routes = true, map[string]int{"old": 1} // nothing listens on port 1
	listeners := map[string]net.Listener{}
	for _, name := range []string{"web", "docs"} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		listeners[name], m.Routes[name] = ln, ln.Addr().(*net.TCPAddr).Port
	}
	if err := state.WritePrivate(filepath.Join(stateDir, m.Project, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\nexit 1\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	base := []string{"--root", root, "--state-dir", stateDir, "--legacy-state-dir", legacyStateDir, "open"}
	for name, route := range map[string]string{"": "web", "app": "web", "docs": "docs"} {
		want := fmt.Sprintf("http://%s:%d\n", m.Hostname, m.Routes[route])
		if out, stderr, code := runCLI(t, append(base, strings.Fields(name+" --print")...)...); code != 0 || out != want {
			t.Errorf("open %s: code=%d %q %s, want %q", name, code, out, stderr, want)
		}
	}
	refused := func(names ...string) {
		t.Helper()
		for _, name := range names {
			if out, stderr, code := runCLI(t, append(base, strings.Fields(name+" --print")...)...); code == 0 || out != "" || !strings.Contains(stderr, "Docker does not answer") {
				t.Errorf("open %s: code=%d %q %s", name, code, out, stderr)
			}
		}
	}
	refused("nginx", "old", "nobody")
	listeners["web"].Close() // docs still answers, and it is not the app
	refused("", "app")
}

// TestListNeverLeaksSecretValues is task 1.5's canary: a secret's resolved
// value must never appear in `list`, `list --json`, or the inventory
// struct's own JSON, since manifests only ever store a reference (design.md
// D6) and Collect never resolves one.
func TestListNeverLeaksSecretValues(t *testing.T) {
	installFakeDocker(t)
	root := initRepo(t)
	composePath := filepath.Join(root, "compose.yaml")
	if err := os.WriteFile(composePath, []byte(fixtureCompose), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(t.TempDir(), "state")
	legacyStateDir := filepath.Join(t.TempDir(), "legacy-state")

	const canary = "canary-leak-check-1-5"
	t.Setenv("SF_TEST_LIST_CANARY", canary)

	_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "--legacy-state-dir", legacyStateDir,
		"--secret", "npm_token=env:SF_TEST_LIST_CANARY", "prepare", "-f", composePath)
	if code != 0 {
		t.Fatalf("prepare failed: %s", stderr)
	}

	out, stderr, code := runCLI(t, "--state-dir", stateDir, "--legacy-state-dir", legacyStateDir, "list")
	if code != 0 {
		t.Fatalf("list failed: %s", stderr)
	}
	if strings.Contains(out, canary) {
		t.Fatalf("list leaked the secret value:\n%s", out)
	}

	jsonOut, stderr, code := runCLI(t, "--state-dir", stateDir, "--legacy-state-dir", legacyStateDir, "list", "--json")
	if code != 0 {
		t.Fatalf("list --json failed: %s", stderr)
	}
	if strings.Contains(jsonOut, canary) {
		t.Fatalf("list --json leaked the secret value:\n%s", jsonOut)
	}

	inv, err := inventory.Collect(inventory.Options{NewStateBase: stateDir, LegacyStateBase: legacyStateDir, Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(inv)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), canary) {
		t.Fatalf("Inventory JSON leaked the secret value:\n%s", b)
	}
}
