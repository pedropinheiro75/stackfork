package dashboard_test

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// The name of a tree is the app (the folder of the main checkout), never the
// slug of a worktree or the prefix of an instance.
func TestTreeUsesTheAppName(t *testing.T) {
	installFakeDocker(t)
	newBase, legacyBase := t.TempDir(), t.TempDir()
	root := filepath.Join(t.TempDir(), "export-user-portal")
	if err := os.Rename(fixtureGitRepo(t, "main"), root); err != nil {
		t.Fatal(err)
	}

	project := "idv-app-isolated-20260922-071e511abe10"
	dir := filepath.Join(legacyBase, project)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	m := &state.Manifest{
		Project: project, Root: root, Branch: "main", Hostname: "app.localhost",
		Files: []string{"compose.yaml"}, Inputs: map[string]string{},
	}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	config := map[string]interface{}{"services": map[string]interface{}{}}
	if err := state.WritePrivate(filepath.Join(dir, "compose.json"), config); err != nil {
		t.Fatal(err)
	}

	srv, err := dashboard.New(newBase, legacyBase, "test", 55801)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "127.0.0.1:55801"
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("GET /: status %d, body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()

	if !regexp.MustCompile(`<h2 class="tree-name" id="[^"]*"><a href="#project/export-user-portal\?path=[^"]*" data-key="[^"]*">export-user-portal</a></h2>`).MatchString(body) {
		t.Errorf("expected the app name as the heading:\n%s", body)
	}
	if strings.Count(body, ">export-user-portal<") != 1 {
		t.Errorf("the app name must appear once, not on every branch:\n%s", body)
	}
}
