//go:build enginecli && (darwin || linux)

package dockerapi

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// jobClient runs the installed Docker CLI against one job on a private
// socket. It keeps stdout and stderr apart and records each request.
type jobClient struct {
	*Job
	dir, host string
	mu        sync.Mutex
	requests  []string
}

func serveClient(t *testing.T, run func(context.Context) (Result, error)) *jobClient {
	t.Helper()
	job, err := NewJob(t.Context(), testImage, run)
	if err != nil {
		t.Fatal(err)
	}
	return serveClientJob(t, job)
}

func serveClientJob(t *testing.T, job *Job) *jobClient {
	t.Helper()
	// Keep the path short enough for a macOS Unix socket.
	dir, err := os.MkdirTemp("/tmp", "sf-job-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	if err := os.Mkdir(filepath.Join(dir, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "test.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	c := &jobClient{Job: job, dir: dir, host: "unix://" + path}
	server := &http.Server{ReadTimeout: time.Second, WriteTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/_ping" {
				c.mu.Lock()
				c.requests = append(c.requests, r.Method+" "+strings.ReplaceAll(r.RequestURI, job.id, "ID"))
				c.mu.Unlock()
			}
			job.ServeHTTP(w, r)
		})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
		c.settled(t)
	})
	return c
}

func (c *jobClient) settled(t *testing.T) {
	t.Helper()
	select {
	case <-c.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the job did not settle")
	}
}

func (c *jobClient) command(t *testing.T, args ...string) (cmd *exec.Cmd, stdout, stderr *bytes.Buffer) {
	t.Helper()
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	stdout, stderr = new(bytes.Buffer), new(bytes.Buffer)
	cmd = exec.CommandContext(ctx, docker, append([]string{"--host", c.host, "run", "--rm"}, args...)...)
	cmd.WaitDelay = time.Second
	cmd.Dir = c.dir
	cmd.Env = []string{"HOME=" + c.dir, "DOCKER_CONFIG=" + filepath.Join(c.dir, "config"), "DOCKER_HOST=" + c.host, "DOCKER_CLI_HINTS=false"}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd, stdout, stderr
}

func (c *jobClient) run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	cmd, out, diag := c.command(t, args...)
	var exit *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), diag.String()
}

func (c *jobClient) sent(t *testing.T, want ...string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.requests, want) {
		t.Fatalf("unexpected requests: %q", c.requests)
	}
	c.requests = nil
}

func TestDockerJob(t *testing.T) {
	create := "POST " + prefix + "/containers/create"
	sequence := []string{create, "POST " + prefix + "/containers/ID/attach?stderr=1&stdout=1&stream=1",
		"POST " + prefix + "/containers/ID/wait?condition=removed", "POST " + prefix + "/containers/ID/start"}
	for _, tc := range []struct {
		name string
		Result
	}{
		{"success", Result{Stdout: []byte("out\x00\xff\n"), Stderr: []byte("diag\n")}},
		{"nonzero", Result{Stdout: bytes.Repeat([]byte("0123456789abcdef"), outputLimit/16), Stderr: []byte("failed\n"), ExitCode: 17}},
		{"silent", Result{ExitCode: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := serveClient(t, func(context.Context) (Result, error) {
				calls.Add(1)
				time.Sleep(1500 * time.Millisecond) // Longer than the server's timeouts.
				return tc.Result, nil
			})
			code, stdout, stderr := c.run(t, testImage)
			if code != int(tc.ExitCode) || stdout != string(tc.Stdout) || stderr != string(tc.Stderr) {
				t.Fatalf("exit %d, %d bytes of output, stderr %q", code, len(stdout), stderr)
			}
			c.sent(t, sequence...)
			c.settled(t)
			if err := c.Err(); err != nil {
				t.Fatal(err)
			}
			// The same command can't run the job again.
			if code, stdout, stderr := c.run(t, testImage); code != 125 || stdout != "" || !strings.Contains(stderr, "job is not available") {
				t.Fatal(code, stdout, stderr)
			}
			c.sent(t, create)
			if calls.Load() != 1 {
				t.Fatal(calls.Load())
			}
		})
	}
	t.Run("refused", func(t *testing.T) {
		c := serveClient(t, unexpectedRun(t))
		for _, args := range [][]string{
			{"--env", "A=1", testImage},
			{"--network", "host", testImage},
			{testImage, "true"},
			{strings.ReplaceAll(testImage, "1", "2")},
		} {
			code, stdout, stderr := c.run(t, args...)
			if code != 125 || stdout != "" || !strings.Contains(stderr, "unsupported container options or image") {
				t.Fatal(args, code, stdout, stderr)
			}
			// The client must not follow with a pull or a second create.
			c.sent(t, create)
		}
	})
	t.Run("failure", func(t *testing.T) {
		private := errors.New("private detail")
		c := serveClient(t, func(context.Context) (Result, error) { return Result{Stdout: []byte("partial")}, private })
		code, stdout, stderr := c.run(t, testImage)
		if code != 125 || stdout != "" || !strings.Contains(stderr, "job failed") || strings.Contains(stderr, "private") {
			t.Fatal(code, stdout, stderr)
		}
		c.sent(t, sequence...)
		c.settled(t)
		if !errors.Is(c.Err(), private) {
			t.Fatal(c.Err())
		}
	})
	t.Run("killed", func(t *testing.T) {
		running := make(chan struct{})
		c := serveClient(t, func(ctx context.Context) (Result, error) {
			close(running)
			<-ctx.Done()
			return Result{}, ctx.Err()
		})
		cmd, _, stderr := c.command(t, testImage)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		select {
		case <-running:
		case err := <-exited:
			t.Fatal(err, stderr)
		}
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-exited
		c.settled(t)
		if !errors.Is(c.Err(), errClient) {
			t.Fatal(c.Err())
		}
	})
}
