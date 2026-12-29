//go:build enginevm && enginecli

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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

const (
	jobReference = "local.invalid/job@" + guest.JobPin
	jobAPI       = "/v1.51/containers/"
)

// guestJob lets the installed Docker client start one prepared boot. The
// client sees only this private socket and an empty configuration.
type guestJob struct {
	*dockerapi.Job
	*jobBoot
	home, socket string
	stop         func()

	mu       sync.Mutex
	requests []string
}

func serveGuestJob(t *testing.T, changed bool) *guestJob {
	t.Helper()
	g := &guestJob{jobBoot: prepareJob(t, changed)}
	job, err := dockerapi.NewJob(t.Context(), jobReference, func(ctx context.Context) (dockerapi.Result, error) {
		result, err := g.run(ctx)
		return dockerapi.Result(result), err
	})
	if err != nil {
		t.Fatal(err)
	}
	g.Job = job
	// Keep the path short enough for a macOS Unix socket.
	g.home, err = os.MkdirTemp("/tmp", "sf-guest-job-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(g.home); err != nil {
			t.Error(err)
		}
	})
	if err := os.Mkdir(filepath.Join(g.home, "config"), 0700); err != nil {
		t.Fatal(err)
	}
	g.socket = filepath.Join(g.home, "test.sock")
	listener, err := net.Listen("unix", g.socket)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadTimeout: time.Second, WriteTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/_ping" {
				g.mu.Lock()
				g.requests = append(g.requests, r.Method+" "+r.RequestURI)
				g.mu.Unlock()
			}
			job.ServeHTTP(w, r)
		})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	g.stop = sync.OnceFunc(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Error(err)
		}
		g.settled(t)
	})
	t.Cleanup(g.stop)
	return g
}

func (g *guestJob) settled(t *testing.T) {
	t.Helper()
	select {
	case <-g.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("the job did not settle")
	}
}

func (g *guestJob) docker(t *testing.T) (cmd *exec.Cmd, stdout, stderr *bytes.Buffer) {
	t.Helper()
	client, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	t.Cleanup(cancel)
	host := "unix://" + g.socket
	stdout, stderr = new(bytes.Buffer), new(bytes.Buffer)
	cmd = exec.CommandContext(ctx, client, "--host", host, "run", "--rm", jobReference)
	cmd.WaitDelay = time.Second
	cmd.Dir = g.home
	cmd.Env = []string{"HOME=" + g.home, "DOCKER_CONFIG=" + filepath.Join(g.home, "config"), "DOCKER_HOST=" + host, "DOCKER_CLI_HINTS=false"}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd, stdout, stderr
}

func (g *guestJob) command(t *testing.T) (code int, stdout, stderr []byte) {
	t.Helper()
	cmd, out, diag := g.docker(t)
	var exit *exec.ExitError
	if err := cmd.Run(); err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), out.Bytes(), diag.Bytes()
}

// sent checks the operations of the whole run and hides only the random ID.
func (g *guestJob) sent(t *testing.T, want ...string) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, request := range g.requests {
		if rest, ok := strings.CutPrefix(request, "POST "+jobAPI); ok && len(rest) > 64 && rest[64] == '/' {
			g.requests[i] = rest[65:]
		}
	}
	if !slices.Equal(g.requests, want) {
		t.Fatalf("unexpected requests: %q", g.requests)
	}
	g.requests = nil
}

func (g *guestJob) closed(t *testing.T) {
	t.Helper()
	g.stop()
	if _, err := os.Lstat(g.socket); !os.IsNotExist(err) {
		t.Fatal("the private socket is still there", err)
	}
}

func TestDockerGuestJob(t *testing.T) {
	create := "POST " + jobAPI + "create"
	sequence := []string{create, "attach?stderr=1&stdout=1&stream=1", "wait?condition=removed", "start"}
	t.Run("exit", func(t *testing.T) {
		g := serveGuestJob(t, false)
		code, stdout, stderr := g.command(t)
		want := jobOutput()
		if code != int(want.ExitCode) || !bytes.Equal(stdout, want.Stdout) || !bytes.Equal(stderr, want.Stderr) {
			t.Fatalf("exit %d with %d and %d bytes", code, len(stdout), len(stderr))
		}
		g.sent(t, sequence...)
		g.settled(t)
		if err := g.Err(); err != nil {
			t.Fatal(err)
		}
		g.retired(t)
		// The same command can't start a second guest.
		code, stdout, stderr = g.command(t)
		if code != 125 || len(stdout) != 0 || !bytes.Contains(stderr, []byte("job is not available")) {
			t.Fatal("repeated the job", code, len(stdout))
		}
		g.sent(t, create)
		g.retired(t)
		g.closed(t)
	})
	t.Run("changed_image", func(t *testing.T) {
		g := serveGuestJob(t, true)
		code, stdout, stderr := g.command(t)
		// Stderr can hold job output here, so report only its size.
		reported := bytes.Contains(stderr, []byte("job failed"))
		if code != 125 || len(stdout) != 0 || !reported {
			t.Fatalf("exit %d with %d and %d bytes, job failure reported: %t", code, len(stdout), len(stderr), reported)
		}
		g.sent(t, sequence...)
		g.settled(t)
		if g.Err() == nil {
			t.Fatal("no error for the owner")
		}
		g.retired(t)
		if code := g.cmd.ProcessState.ExitCode(); code != 4 {
			t.Fatal("the guest did not refuse the image", code)
		}
		g.closed(t)
	})
	t.Run("killed_client", func(t *testing.T) {
		g := serveGuestJob(t, false)
		cmd, _, _ := g.docker(t)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		select {
		case <-g.launched:
		case <-exited:
			t.Fatal("the client left before the guest started")
		}
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-exited
		g.settled(t)
		if g.Err() == nil {
			t.Fatal("no error for the owner")
		}
		g.retired(t)
		g.closed(t)
	})
}
