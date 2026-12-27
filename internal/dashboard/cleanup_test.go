package dashboard_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

func cleanupInstance(t *testing.T, base, project, root string) {
	t.Helper()
	dir := filepath.Join(base, project)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	m := &state.Manifest{Project: project, Root: root, Branch: "main", Hostname: project + ".localhost",
		Files: []string{"compose.yaml"}, Inputs: map[string]string{}}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	cfg := map[string]interface{}{"services": map[string]interface{}{"web": map[string]interface{}{}}}
	if err := state.WritePrivate(filepath.Join(dir, "compose.json"), cfg); err != nil {
		t.Fatal(err)
	}
}

// diskSettles waits for what Disk asks in the background, so that it does not go on with the
// docker of another test.
func diskSettles(t *testing.T, srv *dashboard.Server, host string) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); strings.Contains(doRequest(srv, "GET", "/fragments/disk", host, nil).Body.String(), `data-disk-again aria-busy="true"`); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("still measuring")
		}
	}
}

// Disk counts the environments that each scope of `stackfork prune` has, and only shows the
// commands: /api/run asks a person before it runs one.
func TestDiskCountsEnvironments(t *testing.T) {
	installFakeDocker(t)
	newBase, legacyBase := t.TempDir(), t.TempDir()
	live := filepath.Join(t.TempDir(), "live")
	if out, err := exec.Command("git", "init", "-q", "-b", "main", live).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	cleanupInstance(t, newBase, "sf-live-1", live)
	cleanupInstance(t, newBase, "sf-gone-1", filepath.Join(t.TempDir(), "gone"))
	srv, err := dashboard.New(newBase, legacyBase, "test", 55123)
	if err != nil {
		t.Fatal(err)
	}
	rec := doRequest(srv, "GET", "/fragments/disk", "127.0.0.1:55123", nil)
	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	for command, want := range map[string]string{"stackfork prune --stopped": "2", "stackfork prune --orphaned": "1", "stackfork prune --all": "2"} {
		if _, row, ok := strings.Cut(rec.Body.String(), `<td role="cell">`+want+`</td><td role="cell"><span class="disk-command"><code class="mono">`+command+`</code>`); !ok || !strings.Contains(row, `data-run="`+command+`"`) {
			t.Errorf("no row with %s for %s:\n%s", want, command, rec.Body)
		}
	}
	diskSettles(t, srv, "127.0.0.1:55123")
	if js := doRequest(srv, "GET", "/static/disk.js", "127.0.0.1:55123", nil).Body.String(); js == "" || strings.Contains(js, "prune") {
		t.Fatal("the page must not remove an environment without the question of /api/run")
	}
}
