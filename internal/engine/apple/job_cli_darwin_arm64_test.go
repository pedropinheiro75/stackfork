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
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
)

const jobAPI = "/v1.51/containers/"

// guestJob lets the installed Docker client start one prepared boot. The
// client sees only this private socket and an empty configuration.
type guestJob struct {
	*dockerapi.Job
	*jobBoot
	home, socket string
	image        string // jobReference if empty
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
	host, image := "unix://"+g.socket, jobReference
	if g.image != "" {
		image = g.image
	}
	stdout, stderr = new(bytes.Buffer), new(bytes.Buffer)
	cmd = exec.CommandContext(ctx, client, "--host", host, "run", "--rm", image)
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
		t.Fatal("cannot run the Docker client") // The reason can have a private path.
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
		// A request holds what the client sent, so report only the numbers.
		t.Fatalf("got %d requests, want %d in a fixed order", len(g.requests), len(want))
	}
	g.requests = nil
}

// checkJobOutput requires the exact output of the approved program.
func checkJobOutput(t *testing.T, code int, stdout, stderr []byte) {
	t.Helper()
	want := jobOutput()
	if code != int(want.ExitCode) || !bytes.Equal(stdout, want.Stdout) || !bytes.Equal(stderr, want.Stderr) {
		t.Fatalf("exit %d with %d and %d bytes", code, len(stdout), len(stderr))
	}
}

// checkJobRefused requires an error of the client with this public reason.
func checkJobRefused(t *testing.T, code int, stdout, stderr []byte, reason string) {
	t.Helper()
	// Stderr can hold job output here, so report only its size.
	reported := bytes.Contains(stderr, []byte(reason))
	if code != 125 || len(stdout) != 0 || !reported {
		t.Fatalf("exit %d with %d and %d bytes, reason reported: %t", code, len(stdout), len(stderr), reported)
	}
}

// checkJobOwner requires that the owner saw a delivery, or a failure.
func checkJobOwner(t *testing.T, err error, delivered bool) {
	t.Helper()
	// The owner's reason is private, so don't print it.
	if delivered && err != nil {
		t.Fatal("the owner got an error")
	}
	if !delivered && err == nil {
		t.Fatal("no error for the owner")
	}
}

func (g *guestJob) closed(t *testing.T) {
	t.Helper()
	g.stop()
	if _, err := os.Lstat(g.socket); !os.IsNotExist(err) {
		t.Fatal("the private socket is still there")
	}
}

func TestDockerGuestJob(t *testing.T) {
	create := "POST " + jobAPI + "create"
	sequence := []string{create, "attach?stderr=1&stdout=1&stream=1", "wait?condition=removed", "start"}
	t.Run("exit", func(t *testing.T) {
		g := serveGuestJob(t, false)
		code, stdout, stderr := g.command(t)
		checkJobOutput(t, code, stdout, stderr)
		g.sent(t, sequence...)
		g.settled(t)
		checkJobOwner(t, g.Err(), true)
		g.retired(t)
		// The same command can't start a second guest.
		code, stdout, stderr = g.command(t)
		checkJobRefused(t, code, stdout, stderr, "job is not available")
		g.sent(t, create)
		g.retired(t)
		g.closed(t)
	})
	t.Run("changed_image", func(t *testing.T) {
		g := serveGuestJob(t, true)
		code, stdout, stderr := g.command(t)
		checkJobRefused(t, code, stdout, stderr, "job failed")
		g.sent(t, sequence...)
		g.settled(t)
		checkJobOwner(t, g.Err(), false)
		g.retired(t)
		if code := g.cmd.ProcessState.ExitCode(); code != 4 {
			t.Fatal("the guest did not refuse the image", code)
		}
		g.closed(t)
	})
	t.Run("killed_client", func(t *testing.T) {
		g := serveGuestJob(t, false)
		cmd, _, _ := g.docker(t)
		if cmd.Start() != nil {
			t.Fatal("cannot start the Docker client")
		}
		exited := make(chan error, 1)
		go func() { exited <- cmd.Wait() }()
		select {
		case <-g.launched:
		case <-exited:
			t.Fatal("the client left before the guest started")
		}
		if cmd.Process.Kill() != nil {
			t.Fatal("cannot kill the Docker client")
		}
		<-exited
		g.settled(t)
		checkJobOwner(t, g.Err(), false)
		g.retired(t)
		g.closed(t)
	})
}

// TestDockerJobEndpoint runs the product's endpoint with a function in place of
// the guest, so that it can choose the output and the time of a failure.
func TestDockerJobEndpoint(t *testing.T) {
	serve := func(t *testing.T, run func(context.Context) (dockerapi.Result, error)) (*jobTrial, *guestJob) {
		t.Helper()
		s := newJobTrial(t)
		s.run = run
		home := physicalTemp(t)
		if err := os.Mkdir(filepath.Join(home, "config"), 0700); err != nil {
			t.Fatal(err)
		}
		s.start(t)
		return s, &guestJob{home: home, socket: s.path()}
	}
	large := dockerapi.Result{Stdout: bytes.Repeat([]byte("o"), 1<<20), Stderr: bytes.Repeat([]byte("e"), 1<<20), ExitCode: 9}
	t.Run("delivered", func(t *testing.T) {
		// The endpoint closes right after the last reply. Repeat it, because
		// a lost end of that reply would show only sometimes.
		for range 10 {
			s, g := serve(t, func(context.Context) (dockerapi.Result, error) { return large, nil })
			code, stdout, stderr := g.command(t)
			if code != int(large.ExitCode) || !bytes.Equal(stdout, large.Stdout) || !bytes.Equal(stderr, large.Stderr) {
				t.Fatalf("exit %d with %d and %d bytes", code, len(stdout), len(stderr))
			}
			s.ended(t, nil)
		}
	})
	t.Run("failed", func(t *testing.T) {
		failure := errors.New("no result")
		s, g := serve(t, func(context.Context) (dockerapi.Result, error) { return large, failure })
		code, stdout, stderr := g.command(t)
		checkJobRefused(t, code, stdout, stderr, "job failed")
		s.ended(t, failure)
	})
	t.Run("canceled", func(t *testing.T) {
		var s *jobTrial
		ready := make(chan struct{})
		s, g := serve(t, func(ctx context.Context) (dockerapi.Result, error) {
			<-ready
			s.cancel()
			<-ctx.Done()
			return large, nil // Too late to be a result.
		})
		close(ready)
		code, stdout, stderr := g.command(t)
		checkJobRefused(t, code, stdout, stderr, "job failed")
		s.ended(t, context.Canceled)
	})
	t.Run("stopped_client", func(t *testing.T) {
		running, release := make(chan struct{}), make(chan struct{})
		s, g := serve(t, func(context.Context) (dockerapi.Result, error) {
			close(running)
			<-release
			return large, nil
		})
		cmd, _, _ := g.docker(t)
		if cmd.Start() != nil {
			t.Fatal("cannot start the Docker client")
		}
		defer func() {
			cmd.Process.Kill()
			cmd.Wait()
		}()
		select {
		case <-running:
		case <-time.After(10 * time.Second):
			t.Fatal("the client did not start the job")
		}
		// It keeps its connections, but reads nothing more.
		if cmd.Process.Signal(syscall.SIGSTOP) != nil {
			t.Fatal("cannot stop the Docker client")
		}
		close(release)
		s.ended(t, os.ErrDeadlineExceeded)
	})
}

// TestDockerJobDiagnostics makes each check of a client run fail in a child
// test with synthetic private text. The report of the failure must not have it.
func TestDockerJobDiagnostics(t *testing.T) {
	const variable = "STACKFORK_JOB_DIAGNOSTICS"
	const private = "sentinel-4100c8b4"
	data := []byte(private)
	cases := []struct {
		name string
		fail func(t *testing.T)
	}{
		{"requests", func(t *testing.T) {
			g := &guestJob{requests: []string{"POST " + jobAPI + private, "GET /" + private}}
			g.sent(t, "POST "+jobAPI+"create")
		}},
		{"output", func(t *testing.T) { checkJobOutput(t, jobExitCode, data, data) }},
		{"refusal", func(t *testing.T) { checkJobRefused(t, 125, data, data, "job failed") }},
		{"owner", func(t *testing.T) { checkJobOwner(t, errors.New(private), true) }},
		{"client", func(t *testing.T) {
			g := &guestJob{home: filepath.Join(t.TempDir(), private), socket: private}
			g.command(t)
		}},
		{"cli", func(t *testing.T) {
			s := &jobSession{serveProcess: &serveProcess{cmd: &exec.Cmd{}, done: make(chan struct{})}}
			s.stderr.WriteString(private)
			close(s.done)
			s.ended(t, 1, jobCLIUnconfirmed)
		}},
		{"cli_output", func(t *testing.T) {
			r, w := servePipe(t)
			w.WriteString(private)
			w.Close()
			checkRest(t, r, "")
		}},
	}
	if name := os.Getenv(variable); name != "" {
		for _, tc := range cases {
			if tc.name == name {
				tc.fail(t)
			}
		}
		return
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDockerJobDiagnostics$", "-test.v")
			cmd.Env = append(os.Environ(), variable+"="+tc.name)
			out, _ := cmd.CombinedOutput()
			if !bytes.Contains(out, []byte("--- FAIL: TestDockerJobDiagnostics")) {
				t.Fatal("the check did not fail", cmd.ProcessState.ExitCode(), len(out))
			}
			if bytes.Contains(out, data) {
				t.Fatal("the report has private text", len(out))
			}
		})
	}
}
