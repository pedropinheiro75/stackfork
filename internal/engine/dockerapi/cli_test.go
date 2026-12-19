//go:build enginecli && (darwin || linux)

package dockerapi

import (
	"context"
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

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
)

func runClient(t *testing.T, handle http.HandlerFunc, forced string, args ...string) (string, error) {
	t.Helper()
	return runTool(t, handle, "docker", forced, args...)
}

func runTool(t *testing.T, handle http.HandlerFunc, tool, forced string, args ...string) (string, error) {
	t.Helper()
	docker, err := exec.LookPath(tool)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the path short enough for a macOS Unix socket.
	dir, err := os.MkdirTemp("/tmp", "sf-cli-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	}()
	config := filepath.Join(dir, "config")
	if err := os.Mkdir(config, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "test.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(handle), ReadHeaderTimeout: time.Second, WriteTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	defer func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	}()
	host := "unix://" + path
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if tool == "docker" {
		args = append([]string{"--host", host}, args...)
	}
	cmd := exec.CommandContext(ctx, docker, args...)
	cmd.WaitDelay = time.Second
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "DOCKER_CONFIG=" + config, "DOCKER_HOST=" + host, "COMPOSE_DISABLE_ENV_FILE=1"}
	if forced != "" {
		cmd.Env = append(cmd.Env, "DOCKER_API_VERSION="+forced)
	}
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatal(ctx.Err())
	}
	return strings.TrimSpace(string(out)), err
}

func TestDockerClient(t *testing.T) {
	// Require a versioned request after the ping. A successful reply
	// from /version alone would not prove negotiation.
	var step atomic.Int32
	handle := func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "HEAD" && r.RequestURI == "/_ping":
			step.CompareAndSwap(0, 1)
		case r.Method == "GET" && r.RequestURI == "/v1.51/version":
			step.CompareAndSwap(1, 2)
		}
		Handshake(w, r)
	}
	for _, tc := range []struct {
		name, forced string
		args         []string
		want         string
		success      bool
	}{
		{"auto", "", []string{"version", "--format", "{{.Server.Platform.Name}} {{.Server.APIVersion}}"}, "Stackfork 1.51", true},
		{"older", "1.50", []string{"version", "--format", "{{.Server.APIVersion}}"}, "only Docker API 1.51 is supported", false},
		{"unsupported", "", []string{"ps", "--format", "json"}, "unsupported Docker operation", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := runClient(t, handle, tc.forced, tc.args...)
			if tc.success && step.Load() != 2 {
				t.Fatal("missing version negotiation")
			}
			if (err == nil) != tc.success || !strings.Contains(out, tc.want) {
				t.Fatalf("unexpected client result: %v %q", err, out)
			}
		})
	}
}

func TestDockerList(t *testing.T) {
	h, err := ProjectView("sf-sample", sample())
	if err != nil {
		t.Fatal(err)
	}
	ps := func(args ...string) string {
		t.Helper()
		out, err := runClient(t, h.ServeHTTP, "", append([]string{"ps"}, args...)...)
		if err != nil {
			t.Fatal(err, out)
		}
		return out
	}
	if out := ps("--format", "{{.Names}}"); out != "sf-sample-api-1" {
		t.Fatal(out)
	}
	rows := ps("--all", "--format", "json")
	lines := strings.Split(rows, "\n")
	if len(lines) != 2 {
		t.Fatal("expected two services")
	}
	var listed [2]struct{ Names, Labels, State, Status, Ports string }
	for i, line := range lines {
		if err := json.Unmarshal([]byte(line), &listed[i]); err != nil {
			t.Fatal(err)
		}
	}
	if listed[0].Names != "sf-sample-api-1" || listed[0].State != "running" || listed[0].Ports != "127.0.0.1:42001->18080/tcp" ||
		!strings.Contains(listed[0].Labels, "io.stackfork.root=") || listed[1].Names != "sf-sample-worker-1" || listed[1].State != "exited" || listed[1].Status != "Exited (0)" || listed[1].Ports != "" {
		t.Fatal(listed)
	}
	format := `{{.Label "com.docker.compose.service"}} {{.State}} {{.Status}}`
	if out := ps("-a", "--filter", "label="+projectLabel+"=sf-sample", "--format", format); out != "api running Up\nworker exited Exited (0)" {
		t.Fatal(out)
	}
	if out := ps("-q", "--no-trunc", "--filter", "label="+projectLabel+"=sf-sample", "--filter", "label="+serviceLabel+"=api"); out != strings.Repeat("a", 64) {
		t.Fatal(out)
	}
	if out := ps("-a", "--filter", "label="+projectLabel+"=sf-other", "--format", "json"); out != "" {
		t.Fatal(out)
	}
}

func TestComposePS(t *testing.T) {
	src := sample()
	src[0].Health = "healthy"
	src[0].ConfigHash = strings.Repeat("c", 64)
	h, err := ProjectView("sf-sample", src)
	if err != nil {
		t.Fatal(err)
	}
	config, err := filepath.Abs("../composeplan/testdata/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var inspections atomic.Int32
	handle := func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.RequestURI == prefix+"/containers/"+src[0].ID+"/json" {
			inspections.Add(1)
		}
		h.ServeHTTP(w, r)
	}
	ps := func(project string) []compose.StatusRow {
		t.Helper()
		out, err := runTool(t, handle, "docker-compose", "", "-p", project, "--env-file", os.DevNull, "-f", config, "--profile", "*", "ps", "--all", "--format", "json")
		if err != nil {
			t.Fatal(err, out)
		}
		rows, err := compose.PublicStatus(out)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	rows := ps("sf-sample")
	if len(rows) != 1 || rows[0].Service != "api" || rows[0].State != "running" || rows[0].Health != "healthy" || rows[0].Name != "sf-sample-api-1" {
		t.Fatal(rows)
	}
	if port, ok := compose.PublishedHostPort(rows, "api", 18080); !ok || port != 42001 {
		t.Fatal(port, ok)
	}
	if inspections.Load() != 1 {
		t.Fatal("missing container inspection")
	}
	if rows := ps("sf-other"); len(rows) != 0 || inspections.Load() != 1 {
		t.Fatal("foreign project", rows)
	}
}

func TestDockerLaunch(t *testing.T) {
	f := startFixture(t, &session.Host{})
	h := f.view(t, func(context.Context) error { return nil })
	list := func() (string, error) { return runClient(t, h.ServeHTTP, "", "ps", "--no-trunc", "--quiet") }
	id, err := list()
	if err != nil || id != listedID(t, h) {
		t.Fatal(id, err)
	}
	if err := f.gate.Sleep(); err != nil {
		t.Fatal(err)
	}
	if out, err := list(); err == nil || !strings.Contains(out, "guest service unavailable") || strings.Contains(out, id) {
		t.Fatal(out, err)
	}
}
