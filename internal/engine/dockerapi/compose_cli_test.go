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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

const composeFixture = "services:\n  hello:\n    image: hello-world\n    pull_policy: never\n    network_mode: none\n"

// composeClient runs the installed `docker compose up` against one job. The
// project, the Docker configuration and the socket are private to the test.
type composeClient struct {
	*ComposeJob
	dir, host string
	mu        sync.Mutex
	requests  []string
}

func serveComposeClient(t *testing.T, name string, run func(context.Context) (Result, error)) *composeClient {
	t.Helper()
	plugin, err := exec.LookPath("docker-compose")
	if err != nil {
		t.Fatal(err)
	}
	// Keep the path short enough for a macOS Unix socket. The client reports
	// its directory without symbolic links, and /tmp is one on macOS.
	root, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "sf-up-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	plugins := filepath.Join(dir, "config", "cli-plugins")
	if err := os.MkdirAll(plugins, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(plugin, filepath.Join(plugins, "docker-compose")); err != nil {
		t.Fatal(err)
	}
	c := &composeClient{dir: dir}
	c.write(t, "name: "+name+"\n"+composeFixture)
	c.ComposeJob, err = NewComposeJob(t.Context(), ComposeProject{Name: name, Directory: dir, Image: "sha256:" + strings.Repeat("a", 64)}, run)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "test.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	c.host = "unix://" + path
	server := &http.Server{ReadTimeout: time.Second, WriteTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost {
				step := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
				c.mu.Lock()
				c.requests = append(c.requests, step)
				c.mu.Unlock()
			}
			c.ComposeJob.ServeHTTP(w, r)
		})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		c.Withdraw()
		c.settled(t)
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
	})
	return c
}

func (c *composeClient) write(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(c.dir, "compose.yaml"), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func (c *composeClient) settled(t *testing.T) {
	t.Helper()
	select {
	case <-c.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("the job did not settle")
	}
}

// up starts the client in its own process group, like a shell does. The
// Docker CLI runs Compose as a child, and a terminal signals both.
func (c *composeClient) up(t *testing.T, args ...string) (cmd *exec.Cmd, stdout, stderr *bytes.Buffer) {
	t.Helper()
	return c.command(t, "docker", append([]string{"compose"}, args...)...)
}

func (c *composeClient) command(t *testing.T, tool string, args ...string) (cmd *exec.Cmd, stdout, stderr *bytes.Buffer) {
	t.Helper()
	path, err := exec.LookPath(tool)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	stdout, stderr = new(bytes.Buffer), new(bytes.Buffer)
	cmd = exec.CommandContext(ctx, path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	cmd.Dir = c.dir
	cmd.Env = []string{"HOME=" + c.dir, "PWD=" + c.dir, "DOCKER_CONFIG=" + filepath.Join(c.dir, "config"), "DOCKER_HOST=" + c.host,
		"DOCKER_CLI_HINTS=false", "COMPOSE_DISABLE_ENV_FILE=1"}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd, stdout, stderr
}

func (c *composeClient) run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	cmd, out, diag := c.up(t, args...)
	var exit *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), diag.String()
}

// sent checks the requests that can change something, in order.
func (c *composeClient) sent(t *testing.T, want ...string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if !slices.Equal(c.requests, want) {
		t.Fatalf("unexpected requests: %q", c.requests)
	}
	c.requests = nil
}

func TestDockerComposeJob(t *testing.T) {
	line := func(s string) string { return "hello-1  | " + s + "\n" }
	for _, tc := range []struct {
		name string
		Result
	}{
		{"success", Result{Stdout: []byte("first\nsecond\n"), Stderr: []byte("diag\n")}},
		{"nonzero", Result{Stdout: []byte("out\n"), Stderr: []byte("failed\n"), ExitCode: 17}},
		{"large", Result{Stdout: bytes.Repeat([]byte("0123456789abcde\n"), outputLimit/16)}},
		{"silent", Result{ExitCode: 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := serveComposeClient(t, "sf-up", func(context.Context) (Result, error) {
				calls.Add(1)
				time.Sleep(1500 * time.Millisecond) // Longer than the server's timeouts.
				return tc.Result, nil
			})
			code, stdout, stderr := c.run(t, "up")
			c.settled(t)
			if err := c.Err(); err != nil {
				t.Fatal(err, code, len(stdout), stderr)
			}
			// Compose reports the exit status only in its text.
			want := ""
			for text := range strings.Lines(string(tc.Stdout)) {
				want += line(strings.TrimSuffix(text, "\n"))
			}
			if code != 0 || strings.Count(stdout, "hello-1  | ") != strings.Count(want, "\n") || !strings.Contains(stdout, want) ||
				!strings.Contains(stdout, "exited with code "+strconv.Itoa(int(tc.ExitCode))+"\n") {
				t.Fatalf("exit %d, %d bytes of output, %q", code, len(stdout), stdout[max(0, len(stdout)-200):])
			}
			if diag := string(tc.Stderr); diag != "" && !strings.Contains(stderr, "hello-1  | "+diag) {
				t.Fatalf("%q", stderr)
			}
			c.sent(t, "create", "attach", "start")
			// The same command can't run the job again.
			code, stdout, stderr = c.run(t, "up")
			if code == 0 || stdout != "" || !strings.Contains(stderr, "job is not available") {
				t.Fatal(code, stdout, stderr)
			}
			c.sent(t)
			if calls.Load() != 1 {
				t.Fatal(calls.Load())
			}
		})
	}
	t.Run("refused", func(t *testing.T) {
		c := serveComposeClient(t, "sf-up", unexpectedRun(t))
		head := "name: sf-up\n"
		for name, text := range map[string]string{
			"command":     head + composeFixture + "    command: [\"/bin/sh\"]\n",
			"environment": head + composeFixture + "    environment: [\"A=1\"]\n",
			"bind":        head + composeFixture + "    volumes: [\"/tmp:/host\"]\n",
			"privileged":  head + composeFixture + "    privileged: true\n",
			"host":        head + strings.Replace(composeFixture, "network_mode: none", "network_mode: host", 1),
			"network":     head + strings.Replace(composeFixture, "    network_mode: none\n", "", 1),
			"image":       head + strings.Replace(composeFixture, "hello-world", "hello-world:latest", 1),
			"service":     head + strings.Replace(composeFixture, "hello:", "other:", 1),
			"project":     "name: sf-other\n" + composeFixture,
		} {
			c.write(t, text)
			code, stdout, stderr := c.run(t, "up")
			if code == 0 || strings.Contains(stdout, "Attaching") {
				t.Error(name, code, stdout, stderr)
			}
			c.mu.Lock()
			for _, step := range c.requests {
				if step != "create" {
					t.Error(name, c.requests)
				}
			}
			c.requests = nil
			c.mu.Unlock()
		}
		// The same project and file in another directory isn't approved.
		other := filepath.Join(c.dir, "other")
		if err := os.Mkdir(other, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(other, "compose.yaml"), []byte(head+composeFixture), 0600); err != nil {
			t.Fatal(err)
		}
		if code, stdout, stderr := c.run(t, "--project-directory", other, "-f", filepath.Join(other, "compose.yaml"), "up"); code == 0 ||
			!strings.Contains(stderr, "unsupported container options or image") {
			t.Error(code, stdout, stderr)
		}
		c.sent(t, "create")
		select {
		case <-c.Done():
			t.Error("a refused request used up the job")
		default:
		}
	})
	t.Run("failure", func(t *testing.T) {
		private := errors.New("private detail")
		c := serveComposeClient(t, "sf-up", func(context.Context) (Result, error) { return Result{Stdout: []byte("partial")}, private })
		code, stdout, stderr := c.run(t, "up")
		if code != 1 || strings.Contains(stdout, "partial") || !strings.Contains(stderr, "job failed") || strings.Contains(stderr, "private") {
			t.Fatal(code, stdout, stderr)
		}
		c.sent(t, "create", "attach", "start")
		c.settled(t)
		if !errors.Is(c.Err(), private) {
			t.Fatal(c.Err())
		}
	})
	for name, signal := range map[string]syscall.Signal{"interrupted": syscall.SIGINT, "killed": syscall.SIGKILL} {
		t.Run(name, func(t *testing.T) {
			running := make(chan struct{})
			c := serveComposeClient(t, "sf-up", func(ctx context.Context) (Result, error) {
				close(running)
				<-ctx.Done()
				return Result{}, ctx.Err()
			})
			cmd, stdout, stderr := c.up(t, "up")
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			select {
			case <-running:
			case err := <-exited:
				t.Fatal(err, stdout, stderr)
			}
			if err := syscall.Kill(-cmd.Process.Pid, signal); err != nil {
				t.Fatal(err)
			}
			<-exited
			c.settled(t)
			// After Ctrl-C, the lost event stream and the stop arrive together.
			if err := c.Err(); !errors.Is(err, errClient) && (name == "killed" || !errors.Is(err, errStopped)) {
				t.Fatal(err)
			}
			if name == "killed" {
				c.sent(t, "create", "attach", "start")
				return
			}
			if code := cmd.ProcessState.ExitCode(); code != 130 || !strings.Contains(stderr.String(), "Stopped") {
				t.Fatal(code, stderr)
			}
			c.sent(t, "create", "attach", "start", "stop")
		})
	}
	t.Run("owners", func(t *testing.T) {
		var clients [2]*composeClient
		for i, name := range []string{"sf-one", "sf-two"} {
			clients[i] = serveComposeClient(t, name, func(context.Context) (Result, error) { return Result{Stdout: []byte(name + "\n")}, nil })
		}
		// The first owner's client can't use the second owner's socket.
		one, two := clients[0], clients[1]
		host := one.host
		one.host = two.host
		if code, stdout, stderr := one.run(t, "up"); code == 0 || strings.Contains(stdout+stderr, "sf-two") {
			t.Fatal(code, stdout, stderr)
		}
		one.host = host
		one.sent(t)
		two.sent(t)
		var running [2]*exec.Cmd
		var output [2]*bytes.Buffer
		for i, c := range clients {
			running[i], output[i], _ = c.up(t, "up")
			if err := running[i].Start(); err != nil {
				t.Fatal(err)
			}
		}
		for i, c := range clients {
			if err := running[i].Wait(); err != nil || !strings.Contains(output[i].String(), line(c.project.Name)) {
				t.Error(err, output[i])
			}
			c.settled(t)
			if err := c.Err(); err != nil {
				t.Error(err)
			}
		}
	})
}

// TestDockerComposeTerminal gives the client a terminal of its own with the
// system's script command. Compose then sends other requests and starts its
// keyboard menu, which reads Ctrl-C as a key.
func TestDockerComposeTerminal(t *testing.T) {
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-q", "/dev/null", docker, "compose", "up"}
	if runtime.GOOS == "linux" {
		args = []string{"-q", "-e", "-c", "'" + docker + "' compose up", "/dev/null"}
	}
	for _, interrupt := range []bool{false, true} {
		name := "finished"
		if interrupt {
			name = "interrupted"
		}
		t.Run(name, func(t *testing.T) {
			running := make(chan struct{})
			c := serveComposeClient(t, "sf-up", func(ctx context.Context) (Result, error) {
				close(running)
				if interrupt {
					<-ctx.Done()
					return Result{}, ctx.Err()
				}
				return Result{Stdout: []byte("out line\n"), Stderr: []byte("diag line\n"), ExitCode: 17}, nil
			})
			cmd, stdout, stderr := c.command(t, "script", args...)
			cmd.Env = append(cmd.Env, "TERM=xterm")
			keys, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			defer keys.Close()
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan error, 1)
			go func() { exited <- cmd.Wait() }()
			select {
			case <-running:
			case err := <-exited:
				t.Fatal(err, stdout, stderr)
			}
			if interrupt {
				if _, err := keys.Write([]byte{3}); err != nil {
					t.Fatal(err)
				}
			}
			<-exited
			c.settled(t)
			code, text := cmd.ProcessState.ExitCode(), stdout.String()
			if interrupt {
				if err := c.Err(); !errors.Is(err, errStopped) || code != 1 || !strings.Contains(text, "job was stopped") {
					t.Fatalf("%v, exit %d, %q", err, code, text)
				}
				c.sent(t, "create", "attach", "start", "stop")
				return
			}
			if err := c.Err(); err != nil || code != 0 || !strings.Contains(text, "out line\r\n") ||
				!strings.Contains(text, "diag line\r\n") || !strings.Contains(text, "exited with code 17") {
				t.Fatalf("%v, exit %d, %q", err, code, text)
			}
			c.sent(t, "create", "attach", "start")
		})
	}
}
