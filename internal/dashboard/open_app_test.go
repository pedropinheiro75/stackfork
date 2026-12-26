package dashboard_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// The address of a branch is a link, and Open App a button, only while its app
// runs. Both open the whole URL.
func TestOpenAppFollowsWhatRuns(t *testing.T) {
	installFakeDocker(t)
	newBase := t.TempDir()
	project := "sf-openapp-1"
	dir := filepath.Join(newBase, project)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	m := &state.Manifest{
		Project: project, Root: fixtureGitRepo(t, "main"), Branch: "main", Hostname: project + ".localhost",
		Files: []string{"compose.yaml"}, Inputs: map[string]string{},
		HTTPPorts: []int{3000},
		Ports:     []state.PortAlloc{{Service: "web", Target: 3000, Host: 20060}},
	}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	config := map[string]any{"services": map[string]any{"web": map[string]any{
		"image": "node:22", "ports": []any{map[string]any{"target": 3000, "published": "20060", "protocol": "tcp"}},
	}}}
	if err := state.WritePrivate(filepath.Join(dir, "compose.json"), config); err != nil {
		t.Fatal(err)
	}
	srv, err := dashboard.New(newBase, t.TempDir(), "test", 55950)
	if err != nil {
		t.Fatal(err)
	}
	row := func() string {
		body := doRequest(srv, "GET", "/fragments/environments", "127.0.0.1:55950", nil).Body.String()
		return section(t, body, `<div class="twig-row">`, `<div class="twig-more"`)
	}
	stopped := row()
	if strings.Contains(stopped, `href="http`) || !strings.Contains(stopped, `<span class="twig-address" title="`+project+`.localhost">`) {
		t.Errorf("a stopped branch has no link:\n%s", stopped)
	}

	labels := "com.docker.compose.project=" + project + ",com.docker.compose.service=web,io.stackfork.root=/x"
	b, _ := json.Marshal(map[string]string{"Labels": labels, "State": "running", "Status": "Up", "Ports": ""})
	t.Setenv("DOCKER_FAKE_PS", string(b)+"\n")
	time.Sleep(2100 * time.Millisecond) // the inventory cache TTL
	live, url := row(), "http://"+project+".localhost:20060"
	if strings.Count(live, `href="`+url+`"`) != 2 || !strings.Contains(live, ">"+project+".localhost:20060</a>") || !strings.Contains(live, `aria-label="Open App of `) {
		t.Errorf("the address and the button open %s:\n%s", url, live)
	}
}
