//go:build enginecli && (darwin || linux)

package inventory

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
)

// Both readers invoke docker by name. The shim always starts the real
// client with a fresh environment and only the private test socket.
func useTestClient(t *testing.T, h http.Handler) {
	t.Helper()
	binary, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("expected an absolute Docker CLI path")
	}
	dir, err := os.MkdirTemp("/tmp", "sf-rows-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	const shim = `#!/bin/sh
set -eu
cd "$SF_TEST_DIR"
exec /usr/bin/env -i HOME="$SF_TEST_DIR" DOCKER_CONFIG="$SF_TEST_DIR/config" DOCKER_HOST="$SF_TEST_HOST" "$SF_TEST_CLI" --host "$SF_TEST_HOST" "$@"
`
	if err := os.Mkdir(filepath.Join(dir, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "test.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: h, ReadHeaderTimeout: time.Second, WriteTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(l) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	t.Setenv("SF_TEST_DIR", dir)
	t.Setenv("SF_TEST_CLI", binary)
	t.Setenv("SF_TEST_HOST", "unix://"+path)
	t.Setenv("PATH", dir)
}

func TestEngineInventory(t *testing.T) {
	const project = "sf-sample"
	var active atomic.Value
	publish := func(records ...dockerapi.Container) {
		t.Helper()
		h, err := dockerapi.ProjectView(project, records)
		if err != nil {
			t.Fatal(err)
		}
		active.Store(http.HandlerFunc(h.ServeHTTP))
	}
	publish(
		dockerapi.Container{Project: project, Service: "api", ID: strings.Repeat("a", 64), Running: true, Target: 18080, Published: 42001},
		dockerapi.Container{Project: project, Service: "setup", ID: strings.Repeat("b", 64)},
		dockerapi.Container{Project: project, Service: "worker", ID: strings.Repeat("c", 64), ExitCode: 17},
	)
	useTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		active.Load().(http.HandlerFunc)(w, r)
	}))
	rows, err := listContainers()
	if err != nil || len(rows) != 3 {
		t.Fatalf("inventory: %v %v", rows, err)
	}
	api := rows[0]
	if api.Project != project || api.Service != "api" || api.Health != "" || api.ExitCode != nil || api.State != "running" || api.Name != "sf-sample-api-1" || api.ID != strings.Repeat("a", 12) || len(api.Publishers) != 1 {
		t.Fatal(api)
	}
	port := api.Publishers[0]
	if port["TargetPort"] != json.Number("18080") || port["PublishedPort"] != json.Number("42001") || port["Protocol"] != "tcp" {
		t.Fatal(port)
	}
	if rows[1].ExitCode == nil || *rows[1].ExitCode != 0 || rows[2].ExitCode == nil || *rows[2].ExitCode != 17 {
		t.Fatal(rows)
	}
	states, err := lifecycle.DockerStates(project)
	if err != nil || len(states) != 3 || states["api"] != "running" || states["setup"] != lifecycle.ExitedZero || states["worker"] != "exited" {
		t.Fatal(states, err)
	}
	if states, err := lifecycle.DockerStates("sf-other"); err != nil || len(states) != 0 {
		t.Fatal(states, err)
	}
	for observed, want := range map[string]string{"starting": "health: starting", "healthy": "healthy", "unhealthy": "unhealthy"} {
		publish(dockerapi.Container{Project: project, Service: "api", ID: strings.Repeat("a", 64), Running: true, Health: observed})
		rows, err := listContainers()
		if err != nil || len(rows) != 1 || rows[0].Health != want || rows[0].HealthDetail != "" || rows[0].State != "running" {
			t.Fatal(observed, rows, err)
		}
	}
	publish()
	if rows, err := listContainers(); err != nil || len(rows) != 0 {
		t.Fatal("stale inventory", rows, err)
	}
	if states, err := lifecycle.DockerStates(project); err != nil || len(states) != 0 {
		t.Fatal("stale services", states, err)
	}
	// A peer supporting discovery only must surface as unavailable.
	active.Store(http.HandlerFunc(dockerapi.Handshake))
	if _, err := listContainers(); err == nil {
		t.Fatal("missing listing treated as empty inventory")
	}
	if _, err := lifecycle.DockerStates(project); err == nil {
		t.Fatal("missing listing treated as a stopped service")
	}
}
