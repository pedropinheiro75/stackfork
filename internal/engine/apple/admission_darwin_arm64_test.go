//go:build enginevm && enginecli

package apple

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// Run the separate executable with no PATH, home, Docker or Git settings.
// Keep malformed state in copies. The real checkout must still pass recovery.
func checkAdmission(t *testing.T, root, base string, p preparedAPI) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(work, "stackfork-guest")
	build := exec.CommandContext(ctx, "go", "build", "-tags", "enginevm", "-buildvcs=false", "-o", bin, "../../../cmd/stackfork-guest")
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOENV=off", "GOWORK=off", "GOFLAGS=", "GOPROXY=off", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build checkout command: %v %s", err, out)
	}
	run := func(code int, want string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir = work
		cmd.Env = []string{}
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || (err == nil) != (code == 0) || string(out) != want {
			t.Fatalf("unexpected checkout command result, expected exit %d, got %v and %q", code, err, out)
		}
	}
	port := p.manifest.Ports[0].Host
	run(0, fmt.Sprintf("prepared api on 127.0.0.1:%d\n", port), "check", root, base)
	const usage = "usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR\n"
	run(2, usage, "start", root, base)
	run(2, usage, "check", "--unknown", root, base)
	run(2, usage, "check", "-boot-inputs=", root, base)
	run(1, bundleRefusal, "check", "-boot-inputs", os.Getenv("STACKFORK_VM_INPUTS"), root, base)
	const refusal = "checkout does not match the prepared API trial\n"
	run(1, refusal, "check", ".", base)
	run(1, refusal, "check", root, filepath.Join(work, "absent"))
	if _, err := os.Stat(filepath.Join(work, "absent")); !os.IsNotExist(err) {
		t.Fatal("created state on refusal")
	}
	alias := filepath.Join(work, "alias")
	if err := os.Symlink(base, alias); err != nil {
		t.Fatal(err)
	}
	run(1, refusal, "check", root, alias)

	dir := filepath.Join(work, p.manifest.Project)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(dir, "manifest.json")
	snapshot := filepath.Join(dir, "compose.json")
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	save := func(m state.Manifest) {
		t.Helper()
		if err := state.WritePrivate(manifest, m); err != nil {
			t.Fatal(err)
		}
	}
	write(snapshot, p.snapshot)
	save(p.manifest)
	if err := p.current(root, work); err != nil {
		t.Fatal("identical copy rejected", err)
	}
	for name, edit := range map[string]func(*state.Manifest){
		"project": func(m *state.Manifest) { m.Project += "x" },
		"branch":  func(m *state.Manifest) { m.Branch = "topic" },
		"source":  func(m *state.Manifest) { m.Files = []string{"other.yaml"} },
		"intent":  func(m *state.Manifest) { m.WantRunning = true },
		"route":   func(m *state.Manifest) { m.Routes = map[string]int{"web": 23456} },
		"profile": func(m *state.Manifest) { m.UpProfiles = []string{"other"} },
		"secret":  func(m *state.Manifest) { m.Secrets = map[string]string{"token": "private"} },
	} {
		m := p.manifest
		edit(&m)
		save(m)
		if _, err := CheckPrepared(root, work); !errors.Is(err, composeplan.ErrIdentity) {
			t.Fatal("accepted", name)
		}
	}
	run(1, refusal, "check", root, work)
	save(p.manifest)
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	write(manifest, append([]byte("{\"project\":\"ignored\","), data[1:]...))
	run(1, refusal, "check", root, work)
	save(p.manifest)
	if err := os.Remove(snapshot); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(snapshot, 0700); err != nil {
		t.Fatal(err)
	}
	run(1, refusal, "check", root, work)
	if err := os.Remove(snapshot); err != nil {
		t.Fatal(err)
	}
	write(snapshot, bytes.Repeat([]byte{' '}, 1<<20+1))
	run(1, refusal, "check", root, work)
	write(snapshot, p.snapshot)
	if err := os.Chmod(snapshot, 0644); err != nil {
		t.Fatal(err)
	}
	run(1, refusal, "check", root, work)
	if err := os.Chmod(snapshot, 0600); err != nil {
		t.Fatal(err)
	}

	// Even an internally consistent new allocation invalidates the first one.
	next := stablePortEnd
	if port == next {
		next--
	}
	m := p.manifest
	m.Ports = []state.PortAlloc{m.Ports[0]}
	m.Ports[0].Host = next
	changed := bytes.Replace(p.snapshot, []byte(strconv.Quote(strconv.Itoa(port))), []byte(strconv.Quote(strconv.Itoa(next))), 1)
	m.ConfigSHA256 = digest(changed)
	write(snapshot, changed)
	save(m)
	if got, err := CheckPrepared(root, work); err != nil || got != next || !errors.Is(p.current(root, work), composeplan.ErrIdentity) {
		t.Fatal("did not distinguish a valid new allocation from the original")
	}
	if err := p.current(root, base); err != nil {
		t.Fatal("changed original checkout", err)
	}
	checkBuiltBundle(t, root, base, port)
}
