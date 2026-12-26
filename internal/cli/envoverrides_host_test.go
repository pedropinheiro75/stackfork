package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/state"
)

// An override of a host app comes after the instance's block and after the
// inherited environment; STACKFORK_HOST_RUN stays last (add-env-overrides D2).
func TestHostAppGetsItsOverrides(t *testing.T) {
	t.Setenv("STACKFORK_PORT_RANGE_START", "31500")
	t.Setenv("STACKFORK_PORT_RANGE_END", "31999")
	t.Setenv("INHERITED_FLAG", "from-os")
	root, stateDir, project, psLine := envSetup(t, hostFixture)
	t.Setenv("DOCKER_FAKE_PS", psLine+"\n")
	dir := filepath.Join(stateDir, project)
	writeOverrides(t, dir, "app", "DATABASE_URL", "postgres://override", "app", "INHERITED_FLAG", "from-override",
		"app", "ENABLE_GUEST_ACCESS", "true", "other", "NOT_FOR_APP", "x")
	out := filepath.Join(t.TempDir(), "env.txt")
	if _, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "host", "app", "--", "sh", "-c", "env > '"+filepath.ToSlash(out)+"'"); code != 0 {
		t.Fatalf("host: %s", stderr)
	}
	b, _ := os.ReadFile(out)
	text := string(b)
	for _, want := range []string{"DATABASE_URL=postgres://override\n", "INHERITED_FLAG=from-override\n", "ENABLE_GUEST_ACCESS=true\n", "STACKFORK_HOST_RUN=1\n"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	if strings.Contains(text, "INHERITED_FLAG=from-os") {
		t.Error("the inherited value must not survive next to the override")
	}
	if strings.Contains(text, "NOT_FOR_APP") {
		t.Error("another service's override leaked")
	}
}

func TestHostChildEnvOrder(t *testing.T) {
	dir := t.TempDir()
	writeOverrides(t, dir, "app", "A", "override")
	env := hostChildEnv(dir, "app", "A=block\nB=block", "PORT=1")
	var order []string
	for _, e := range env {
		if strings.HasPrefix(e, "A=") || strings.HasPrefix(e, "PORT=") || strings.HasPrefix(e, "STACKFORK_HOST_RUN=") {
			order = append(order, e)
		}
	}
	if got := strings.Join(order, ","); got != "A=block,A=override,PORT=1,STACKFORK_HOST_RUN=1" {
		t.Errorf("order %s", got)
	}
}

// The log of an app starts with it. From then on it has none of the values that an
// override had before. A run in a terminal writes to the terminal, so the log stays.
func TestAHostAppForgetsWhatWasReplaced(t *testing.T) {
	t.Setenv("STACKFORK_PORT_RANGE_START", "31500")
	t.Setenv("STACKFORK_PORT_RANGE_END", "31999")
	root, stateDir, project, psLine := envSetup(t, hostFixture)
	t.Setenv("DOCKER_FAKE_PS", psLine+"\n")
	dir := filepath.Join(stateDir, project)
	writeOverrides(t, dir, "app", "API_TOKEN", "the-new-value")
	o, err := state.ReadEnvOverrides(dir)
	if err != nil {
		t.Fatal(err)
	}
	o.Replaced = map[string][]string{"app": {"API_TOKEN"}, "other": {"X_KEY"}}
	if err := o.Write(dir); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ args, want string }{{"host app", "map[app:[API_TOKEN] other:[X_KEY]]"}, {"host --supervise app", "map[other:[X_KEY]]"}} {
		args := append([]string{"--root", root, "--state-dir", stateDir}, strings.Fields(c.args)...)
		if _, stderr, code := runCLI(t, append(args, "--", "true")...); code != 0 {
			t.Fatalf("%s: %s", c.args, stderr)
		}
		if o, err := state.ReadEnvOverrides(dir); err != nil || fmt.Sprint(o.Replaced) != c.want {
			t.Errorf("%s: %+v %v", c.args, o, err)
		}
	}
}
