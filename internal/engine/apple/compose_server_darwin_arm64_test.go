//go:build enginecli

package apple

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

const composeServices = "services:\n  hello:\n    image: hello-world\n    pull_policy: never\n    network_mode: none\n"

// composeTrial serves one approved project to the installed Compose client.
// The client has its own home and configuration. Its saved context leads to
// another private socket, which must never get a connection.
type composeTrial struct {
	*jobTrial
	project dockerapi.ComposeProject
	saved   []byte
	calls   atomic.Int32
	strays  atomic.Int32
}

func newComposeTrial(t *testing.T, run func(context.Context) (dockerapi.Result, error)) *composeTrial {
	t.Helper()
	c := &composeTrial{jobTrial: newJobTrial(t)}
	t.Cleanup(func() {
		c.cancel()
		if c.closed() {
			return
		}
		// Only a failed test gets here. Its server may still be running.
		select {
		case <-c.done:
		case <-time.After(10 * time.Second):
		}
		c.close()
	})
	// Compose reports a directory without links, and the path of a socket is short.
	dir, err := os.MkdirTemp("/private/tmp", "sf-up-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	c.project = dockerapi.ComposeProject{Name: "sf-approved", Directory: dir, Image: "sha256:" + guest.HelloBlobs()[1]}
	c.newJob = func(ctx context.Context, run func(context.Context) (dockerapi.Result, error)) (dockerJob, error) {
		return dockerapi.NewComposeJob(ctx, c.project, run)
	}
	c.run = func(ctx context.Context) (dockerapi.Result, error) {
		c.calls.Add(1)
		return run(ctx)
	}
	writeCompose(t, dir, c.project.Name)
	plugin, err := exec.LookPath("docker-compose")
	if err != nil {
		t.Fatal(err)
	}
	plugins := filepath.Join(dir, "config", "cli-plugins")
	if err := errors.Join(os.MkdirAll(plugins, 0700), os.Symlink(plugin, filepath.Join(plugins, "docker-compose"))); err != nil {
		t.Fatal(err)
	}
	other, err := net.Listen("unix", filepath.Join(dir, "saved.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { other.Close() })
	go func() {
		for {
			conn, err := other.Accept()
			if err != nil {
				return
			}
			c.strays.Add(1)
			conn.Close()
		}
	}()
	for _, args := range [][]string{
		{"context", "create", "saved", "--docker", "host=unix://" + other.Addr().String()},
		{"context", "use", "saved"},
	} {
		if code, _, stderr := c.docker(t, dir, "", args...); code != 0 {
			t.Fatal(code, stderr)
		}
	}
	if c.saved, err = os.ReadFile(c.config()); err != nil || !bytes.Contains(c.saved, []byte(`"saved"`)) {
		t.Fatal("no saved context", err)
	}
	return c
}

func writeCompose(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("name: "+name+"\n"+composeServices), 0600); err != nil {
		t.Fatal(err)
	}
}

func (c *composeTrial) config() string {
	return filepath.Join(c.project.Directory, "config", "config.json")
}

// closed reports whether both handles of the endpoint directory are closed.
func (c *composeTrial) closed() bool {
	_, up := c.up.Stat(".")
	_, root := c.root.Stat(".")
	return errors.Is(up, os.ErrClosed) && errors.Is(root, os.ErrClosed)
}

// docker never stops the test, because a job can call it from its own goroutine.
func (c *composeTrial) docker(t *testing.T, dir, host string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	path, err := exec.LookPath("docker")
	if err != nil {
		t.Error(err)
		return -1, "", ""
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var out, diag bytes.Buffer
	cmd := exec.CommandContext(ctx, path, args...)
	// The Docker CLI runs Compose as a child. End both.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	home := c.project.Directory
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &out, &diag
	cmd.Env = []string{"HOME=" + home, "PWD=" + dir, "TMPDIR=" + home, "DOCKER_CONFIG=" + filepath.Join(home, "config"),
		"DOCKER_CLI_HINTS=false", "COMPOSE_DISABLE_ENV_FILE=1"}
	if host != "" {
		cmd.Env = append(cmd.Env, "DOCKER_HOST="+host)
	}
	var exit *exec.ExitError
	if err := cmd.Run(); ctx.Err() != nil || err != nil && !errors.As(err, &exit) {
		t.Error("the client did not end", err)
	}
	return cmd.ProcessState.ExitCode(), out.String(), diag.String()
}

func (c *composeTrial) compose(t *testing.T, dir string) (code int, stdout, stderr string) {
	t.Helper()
	return c.docker(t, dir, "unix://"+c.path(), "compose", "up")
}

// silent connects a peer that sends nothing. The server accepts its clients in
// order, so its answer to a later one proves that it has this peer. Like docker,
// it never stops the test.
func (c *composeTrial) silent(t *testing.T) (net.Conn, error) {
	dial := func(context.Context, string, string) (net.Conn, error) { return net.Dial("unix", c.path()) }
	peer, err := dial(t.Context(), "", "")
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { peer.Close() })
	later := http.Client{Timeout: jobIdle, Transport: &http.Transport{DisableKeepAlives: true, DialContext: dial}}
	resp, err := later.Get("http://docker/_ping")
	if err != nil {
		return nil, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(resp.Status)
	}
	return peer, nil
}

// delivered checks what the client printed. Compose exits 0 for every status
// of the job, and has the status only in its text.
func (c *composeTrial) delivered(t *testing.T, want dockerapi.Result) {
	t.Helper()
	code, stdout, stderr := c.compose(t, c.project.Directory)
	const prefix = "hello-1  | "
	var lines strings.Builder
	for line := range strings.Lines(string(want.Stdout)) {
		lines.WriteString(prefix + line)
	}
	if code != 0 || strings.Count(stdout, prefix) != bytes.Count(want.Stdout, []byte("\n")) || !strings.Contains(stdout, lines.String()) ||
		!strings.Contains(stdout, "hello-1 exited with code "+strconv.Itoa(int(want.ExitCode))+"\n") {
		t.Fatalf("exit %d, %d bytes of output, %q, %q", code, len(stdout), stdout[max(0, len(stdout)-200):], stderr)
	}
	if strings.Count(stderr, prefix) != bytes.Count(want.Stderr, []byte("\n")) || !strings.Contains(stderr, prefix+string(want.Stderr)) {
		t.Fatalf("%q", stderr)
	}
}

// finished checks the owner's result and that nothing is left. The client can't
// run the job again, and doesn't turn to its saved context instead.
func (c *composeTrial) finished(t *testing.T, want error) {
	t.Helper()
	c.ended(t, want)
	if !c.closed() {
		t.Error("the endpoint directory is still open")
	}
	if code, _, stderr := c.compose(t, c.project.Directory); code == 0 || !strings.Contains(stderr, c.path()) {
		t.Error("the client did not report the closed socket", code, stderr)
	}
	if calls, strays := c.calls.Load(), c.strays.Load(); calls != 1 || strays != 0 {
		t.Error("unexpected runs or connections to the saved context", calls, strays)
	}
	if saved, err := os.ReadFile(c.config()); err != nil || !bytes.Equal(saved, c.saved) {
		t.Error("the saved context changed", err)
	}
}

func TestComposeJobServer(t *testing.T) {
	short := dockerapi.Result{Stdout: []byte("first\nsecond\n"), Stderr: []byte("diag\n")}
	t.Run("success", func(t *testing.T) {
		result := dockerapi.Result{Stdout: bytes.Repeat([]byte("0123456789abcde\n"), 1<<16), Stderr: short.Stderr}
		c := newComposeTrial(t, func(context.Context) (dockerapi.Result, error) {
			time.Sleep(jobIdle + 500*time.Millisecond) // Longer than the server's limits.
			return result, nil
		})
		c.start(t)
		c.delivered(t, result)
		c.finished(t, nil)
	})
	t.Run("nonzero", func(t *testing.T) {
		result := dockerapi.Result{Stdout: []byte("out\n"), Stderr: []byte("failed\n"), ExitCode: 17}
		c := newComposeTrial(t, func(context.Context) (dockerapi.Result, error) { return result, nil })
		c.start(t)
		c.delivered(t, result)
		c.finished(t, nil)
	})
	t.Run("refused", func(t *testing.T) {
		c := newComposeTrial(t, func(context.Context) (dockerapi.Result, error) { return short, nil })
		c.start(t)
		// Another name, and the approved name in another directory. The server
		// refuses the first one's queries and the second one's create. A client
		// that fails on its own has neither answer.
		for folder, other := range map[string]struct{ name, refusal string }{
			"name":      {"sf-other", "unsupported request framing or target"},
			"directory": {c.project.Name, "unsupported container options or image"},
		} {
			dir := filepath.Join(c.project.Directory, folder)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			writeCompose(t, dir, other.name)
			if code, stdout, stderr := c.compose(t, dir); code == 0 || strings.Contains(stdout, "Attaching") || c.calls.Load() != 0 ||
				!strings.Contains(stderr, "Error response from daemon: "+other.refusal) {
				t.Error("the server did not refuse another", folder, code, stdout, stderr)
			}
		}
		// The approved project still gets its only run.
		c.delivered(t, short)
		c.finished(t, nil)
	})
	t.Run("once", func(t *testing.T) {
		var c *composeTrial
		c = newComposeTrial(t, func(context.Context) (dockerapi.Result, error) {
			// The same project can't run it a second time meanwhile. This client
			// finds the running container and tries to replace it.
			if code, stdout, stderr := c.compose(t, c.project.Directory); code != 1 || !strings.Contains(stderr, "Error response from daemon") {
				t.Error(code, stdout, stderr)
			}
			return short, nil
		})
		c.start(t)
		c.delivered(t, short)
		c.finished(t, nil)
	})
	t.Run("canceled", func(t *testing.T) {
		var c *composeTrial
		var opened time.Time
		peers, release := make(chan net.Conn, 1), make(chan struct{})
		c = newComposeTrial(t, func(ctx context.Context) (dockerapi.Result, error) {
			opened = time.Now()
			if peer, err := c.silent(t); err != nil {
				t.Error("the server did not accept the silent peer", err)
			} else {
				peers <- peer
			}
			c.cancel()
			<-ctx.Done()
			select {
			case <-release:
			case <-t.Context().Done():
			}
			return short, nil // Too late to be a result.
		})
		c.start(t)
		// The client hears only that the job failed, before the function returns.
		code, stdout, stderr := c.compose(t, c.project.Directory)
		if code != 1 || !strings.Contains(stderr, "job failed") || strings.Contains(stdout+stderr, "first") || strings.Contains(stdout+stderr, "cancel") {
			t.Fatal(code, stdout, stderr)
		}
		// The owner still waits for the function, and then learns the reason.
		select {
		case <-c.done:
			t.Fatal("the server ended before the function")
		default:
		}
		var peer net.Conn
		select {
		case peer = <-peers:
		default:
			t.Fatal("no silent peer")
		}
		// It is still connected, so only the drain can end it.
		if err := peer.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if _, err := peer.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal("the silent peer was not connected", err)
		}
		began := time.Now()
		close(release)
		select {
		case err := <-c.done:
			if took := time.Since(began); took > jobIdle/2 {
				t.Error("the server ended late", took)
			}
			// A failed drain also has the reason of the cancellation.
			if errors.Is(err, errJobConnections) {
				t.Error("the server left a connection open")
			}
			c.done <- err // For ended.
		case <-time.After(10 * time.Second):
			t.Fatal("the endpoint did not close")
		}
		// The server has closed the peer by now. After jobIdle it would do that
		// without a drain.
		if err := peer.SetReadDeadline(time.Now().Add(jobIdle / 10)); err != nil {
			t.Fatal(err)
		}
		if n, err := peer.Read(make([]byte, 1)); n != 0 || !closedByPeer(err) || time.Since(opened) >= jobIdle {
			t.Error("the drain did not close the silent peer", n, err, time.Since(opened))
		}
		c.finished(t, context.Canceled)
	})
	t.Run("invalid", func(t *testing.T) {
		c := newComposeTrial(t, func(context.Context) (dockerapi.Result, error) { return short, nil })
		approved := c.project
		for name, change := range map[string]func(*dockerapi.ComposeProject){
			"name":      func(p *dockerapi.ComposeProject) { p.Name = "Not A Name" },
			"directory": func(p *dockerapi.ComposeProject) { p.Directory = "relative" },
			"image":     func(p *dockerapi.ComposeProject) { p.Image = dockerapi.HelloReference },
		} {
			c.project = approved
			change(&c.project)
			if err := c.serve(c.ctx, c.jobEndpoint); err == nil || len(c.lines) != 0 {
				t.Error("published an invalid", name, err)
			}
			if _, err := os.Lstat(c.path()); !errors.Is(err, os.ErrNotExist) {
				t.Error("bound the socket for an invalid", name, err)
			}
		}
		if err := c.remove(); err != nil || !c.closed() || c.calls.Load() != 0 {
			t.Fatal("the endpoint was not removed", err, c.calls.Load())
		}
		c.checkGone(t)
	})
}
