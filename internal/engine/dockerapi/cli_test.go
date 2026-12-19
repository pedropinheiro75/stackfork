//go:build enginecli && (darwin || linux)

package dockerapi

import (
	"context"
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
)

func TestDockerClient(t *testing.T) {
	docker, err := exec.LookPath("docker")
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
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, docker, append([]string{"--host", host}, tc.args...)...)
			cmd.WaitDelay = time.Second
			cmd.Dir = dir
			cmd.Env = []string{"HOME=" + dir, "DOCKER_CONFIG=" + config, "DOCKER_HOST=" + host}
			if tc.forced != "" {
				cmd.Env = append(cmd.Env, "DOCKER_API_VERSION="+tc.forced)
			}
			out, err := cmd.CombinedOutput()
			if tc.success && step.Load() != 2 {
				t.Fatal("missing version negotiation")
			}
			if ctx.Err() != nil || (err == nil) != tc.success || !strings.Contains(string(out), tc.want) {
				t.Fatalf("unexpected client result: %v %q", err, out)
			}
		})
	}
}
