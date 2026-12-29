//go:build enginevm && enginecli

package apple

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Spelled out, so that a fault in the shared wording can't hide.
const (
	jobCLIRefused     = "stackfork: guest job endpoint not started. Check the bundle, its SHA-256 and the boot inputs\n"
	jobCLIUnconfirmed = "stackfork: guest job not confirmed. Do not rely on the output of the Docker client\n"
	jobCLILeftover    = "stackfork: guest job not confirmed. Do not rely on the output of the Docker client. Its private files were not removed\n"
)

// builtJob is the ordinary CLI and one trusted job bundle, outside a checkout.
// No message here has a path, a request or any output of the job.
// With blobs, it serves hello-world from that directory.
type builtJob struct {
	work, home, cli, bundle, pin, kernel, blobs string
	goTool                                      string
	env                                         []string // for a build with a private cache
}

func newBuiltJob(t *testing.T) *builtJob {
	t.Helper()
	b := &builtJob{work: physicalTemp(t), kernel: bootInputs(t)}
	b.home, b.cli = filepath.Join(b.work, "home"), filepath.Join(b.work, "stackfork")
	if os.MkdirAll(filepath.Join(b.home, "config"), 0700) != nil {
		t.Fatal("cannot create the private home")
	}
	b.goTool, b.env = localBuildEnv(t, b.work)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	// No build tag: this is the executable that a user gets.
	build := exec.CommandContext(ctx, b.goTool, "build", "-buildvcs=false", "-o", b.cli, "../../../cmd/stackfork")
	build.Env = b.env
	if build.Run() != nil {
		t.Fatal("cannot build Stackfork", build.ProcessState.ExitCode())
	}
	b.bundle = buildJobBundle(t, b.env)
	helper, err := os.ReadFile(filepath.Join(b.bundle, "stackfork-guest"))
	if err != nil {
		t.Fatal("missing job helper")
	}
	b.pin = digest(helper)
	return b
}

// jobSession is one run of the built CLI with its published socket.
type jobSession struct {
	*serveProcess
	*jobEndpoint
	client *guestJob
	out    *os.File
	helper int
	copy   string // the private directory of the helper
}

func (b *builtJob) start(t *testing.T, bundle, pin, kernel string) *jobSession {
	t.Helper()
	out, w := servePipe(t)
	s := &jobSession{serveProcess: &serveProcess{done: make(chan struct{})}, out: out}
	s.cmd = exec.Command(b.cli, "engine", "serve-job", bundle, pin, kernel)
	if b.blobs != "" {
		s.cmd = exec.Command(b.cli, "engine", "serve-hello", bundle, pin, kernel, b.blobs)
	}
	// The command finds no Docker client, checkout or configuration here.
	s.cmd.Dir, s.cmd.Env = b.work, []string{"HOME=" + b.home, "PATH=/nonexistent"}
	s.cmd.Stdout, s.cmd.Stderr = w, &s.stderr
	s.cmd.WaitDelay = 5 * time.Second
	if s.cmd.Start() != nil || w.Close() != nil {
		t.Fatal("cannot start the CLI")
	}
	go func() {
		defer close(s.done)
		s.err = s.cmd.Wait()
	}()
	t.Cleanup(func() {
		s.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-s.done:
		case <-time.After(30 * time.Second):
			s.cmd.Process.Kill()
			<-s.done
		}
	})
	return s
}

func (b *builtJob) serve(t *testing.T) *jobSession {
	t.Helper()
	s := b.start(t, b.bundle, b.pin, b.kernel)
	if s.out.SetReadDeadline(time.Now().Add(40*time.Second)) != nil {
		t.Fatal("cannot limit the wait for the endpoint")
	}
	var line []byte
	for next := make([]byte, 1); !bytes.HasSuffix(line, []byte("\n")); line = append(line, next...) {
		if _, err := io.ReadFull(s.out, next); err != nil || len(line) > statusOutputLimit {
			t.Fatal("the CLI published no endpoint", len(line))
		}
	}
	path, ok := strings.CutPrefix(strings.TrimSuffix(string(line), "\n"), "unix://")
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if !ok || filepath.Dir(dir) != "/private/tmp" || err != nil || info.Mode() != os.ModeDir|0700 || !owned(info) {
		t.Fatal("the endpoint is not private")
	}
	held, err := openJobDir(dir)
	if err != nil {
		t.Fatal("the endpoint is not private")
	}
	t.Cleanup(held.close)
	s.jobEndpoint = &jobEndpoint{held}
	socket, err := os.Lstat(s.path())
	if err != nil || string(line) != s.line() || s.take(idOf(socket)) != nil {
		t.Fatal("the CLI published no private socket")
	}
	s.client = &guestJob{home: b.home, socket: path}
	if b.blobs != "" {
		s.client.image = "hello-world"
	}
	s.helper = jobChild(s.cmd.Process.Pid, probeCommand)
	s.copy = jobWorkingDir(s.helper)
	if s.helper == 0 || filepath.Dir(s.copy) != "/private/tmp" {
		t.Fatal("the CLI runs no private copy of the helper")
	}
	return s
}

// ended requires this exit code and exactly these messages.
func (s *jobSession) ended(t *testing.T, code int, stderr string) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(30 * time.Second):
		t.Fatal("the CLI did not exit")
	}
	if got := s.cmd.ProcessState.ExitCode(); got != code || s.stderr.String() != stderr {
		t.Fatal("unexpected end of the CLI", got, s.stderr.Len())
	}
	// The endpoint was the only line on stdout.
	checkRest(t, s.out, "")
}

// removed requires that neither the socket nor the private copy is left.
func (s *jobSession) removed(t *testing.T) {
	t.Helper()
	s.checkGone(t)
	if _, err := os.Lstat(s.copy); !os.IsNotExist(err) {
		t.Fatal("the CLI left its private copy")
	}
}

// jobChild returns the child of a process with this program name, or zero.
func jobChild(parent int, name string) (pid int) {
	out, err := exec.Command("/bin/ps", "-axo", "pid=,ppid=,comm=").Output()
	if err != nil {
		return 0
	}
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) == 3 && fields[1] == strconv.Itoa(parent) && filepath.Base(fields[2]) == name {
			pid, _ = strconv.Atoi(fields[0])
			return pid
		}
	}
	return 0
}

// jobWorkingDir returns the working directory of a process. The helper starts
// by a relative name in its private copy.
func jobWorkingDir(pid int) string {
	out, err := exec.Command("/usr/sbin/lsof", "-a", "-p", strconv.Itoa(pid), "-d", "cwd", "-Fn").Output()
	if err != nil {
		return ""
	}
	for line := range strings.Lines(string(out)) {
		if dir, ok := strings.CutPrefix(line, "n"); ok {
			return strings.TrimSuffix(dir, "\n")
		}
	}
	return ""
}

// run starts the real client in the background and returns once the launcher
// runs.
func (s *jobSession) run(t *testing.T) (client *exec.Cmd, exited chan struct{}, launcher int) {
	t.Helper()
	client, _, _ = s.client.docker(t)
	if client.Start() != nil {
		t.Fatal("cannot start the Docker client")
	}
	exited = make(chan struct{})
	go func() {
		defer close(exited)
		client.Wait()
	}()
	t.Cleanup(func() {
		client.Process.Kill()
		<-exited
	})
	for limit := time.Now().Add(15 * time.Second); time.Now().Before(limit); time.Sleep(5 * time.Millisecond) {
		if launcher = jobChild(s.helper, "launcher"); launcher != 0 {
			return client, exited, launcher
		}
	}
	t.Fatal("no guest started")
	return nil, nil, 0
}

// gone requires the end of a process that this test can't join. A limit of zero
// allows no wait.
func gone(t *testing.T, pid int, limit time.Duration) {
	t.Helper()
	for end := time.Now().Add(limit); syscall.Kill(pid, 0) != syscall.ESRCH; time.Sleep(10 * time.Millisecond) {
		if !time.Now().Before(end) {
			t.Fatal("a process outlived its owner")
		}
	}
}

// TestBuiltDockerJob runs the installed Docker client against the ordinary
// Stackfork executable. It needs no Docker daemon.
func TestBuiltDockerJob(t *testing.T) {
	b := newBuiltJob(t)
	t.Run("refused", func(t *testing.T) {
		refuse := func(name, bundle, pin, kernel string) {
			t.Helper()
			s := b.start(t, bundle, pin, kernel)
			t.Log("the CLI must refuse", name)
			s.ended(t, 1, jobCLIRefused)
		}
		refuse("another digest", b.bundle, strings.Repeat("0", 64), b.kernel)
		refuse("the inputs as bundle", b.kernel, b.pin, b.kernel)
		refuse("the bundle as inputs", b.bundle, b.pin, b.bundle)
		link := filepath.Join(b.work, "link")
		if os.Symlink(b.bundle, link) != nil {
			t.Fatal("cannot link the bundle")
		}
		refuse("a linked bundle", link, b.pin, b.kernel)
		for _, name := range []string{"init", "job", "launcher", probeCommand} {
			changed := copyJobFiles(t, b.bundle, "init", "job", "launcher", probeCommand)
			damage(t, filepath.Join(changed, name))
			refuse(name, changed, b.pin, b.kernel)
		}
		changed := copyJobFiles(t, b.kernel, jobKernelNames()...)
		damage(t, filepath.Join(changed, "vsock.ko"))
		refuse("a changed module", b.bundle, b.pin, changed)
	})
	t.Run("exit", func(t *testing.T) {
		bundle := copyJobFiles(t, b.bundle, "init", "job", "launcher", probeCommand)
		kernel := copyJobFiles(t, b.kernel, jobKernelNames()...)
		source := *b
		source.bundle, source.kernel = bundle, kernel
		s := source.serve(t)
		// The checked copy counts from here on, not the source.
		for _, path := range []string{filepath.Join(bundle, "launcher"), filepath.Join(bundle, "init"), filepath.Join(kernel, "Image")} {
			damage(t, path)
		}
		began := time.Now()
		code, stdout, stderr := s.client.command(t)
		checkJobOutput(t, code, stdout, stderr)
		t.Logf("one client run in %s", time.Since(began).Round(time.Millisecond))
		s.ended(t, 0, "")
		s.removed(t)
		// The same command finds nothing that could run the job again.
		if code, stdout, _ := s.client.command(t); code == 0 || code == jobExitCode || len(stdout) != 0 {
			t.Fatal("repeated the job", code, len(stdout))
		}
	})
	t.Run("wrong_image", func(t *testing.T) {
		s := b.serve(t)
		cmd, stdout, stderr := s.client.docker(t)
		cmd.Args[len(cmd.Args)-1] = "local.invalid/job@sha256:" + strings.Repeat("1", 64)
		cmd.Run()
		checkJobRefused(t, cmd.ProcessState.ExitCode(), stdout.Bytes(), stderr.Bytes(), "unsupported container options or image")
		// A refusal leaves the job for the right image.
		code, out, diag := s.client.command(t)
		checkJobOutput(t, code, out, diag)
		s.ended(t, 0, "")
		s.removed(t)
	})
	t.Run("interrupted_idle", func(t *testing.T) {
		s := b.serve(t)
		if s.cmd.Process.Signal(os.Interrupt) != nil {
			t.Fatal("cannot interrupt the CLI")
		}
		s.ended(t, 1, jobCLIUnconfirmed)
		s.removed(t)
	})
	t.Run("interrupted", func(t *testing.T) {
		s := b.serve(t)
		client, exited, launcher := s.run(t)
		if s.cmd.Process.Signal(syscall.SIGTERM) != nil {
			t.Fatal("cannot stop the CLI")
		}
		s.ended(t, 1, jobCLIUnconfirmed)
		gone(t, launcher, 0)
		gone(t, s.helper, 0)
		<-exited
		if code := client.ProcessState.ExitCode(); code != 125 {
			t.Error("the client of a stopped job got another result", code)
		}
		s.removed(t)
	})
	t.Run("killed_client", func(t *testing.T) {
		s := b.serve(t)
		client, exited, launcher := s.run(t)
		if client.Process.Kill() != nil {
			t.Fatal("cannot kill the Docker client")
		}
		<-exited
		s.ended(t, 1, jobCLIUnconfirmed)
		gone(t, launcher, 0)
		s.removed(t)
	})
	t.Run("killed_helper", func(t *testing.T) {
		s := b.serve(t)
		_, exited, launcher := s.run(t)
		if syscall.Kill(s.helper, syscall.SIGKILL) != nil {
			t.Fatal("cannot kill the helper")
		}
		s.ended(t, 1, jobCLIUnconfirmed)
		<-exited
		// Nobody can join the launcher here. It ends with its connection, or at
		// its own limit of 15 seconds.
		gone(t, launcher, 20*time.Second)
		s.removed(t)
	})
	t.Run("killed_cli", func(t *testing.T) {
		s := b.serve(t)
		_, exited, launcher := s.run(t)
		if s.cmd.Process.Kill() != nil {
			t.Fatal("cannot kill the CLI")
		}
		<-s.done
		<-exited
		gone(t, s.helper, 20*time.Second)
		gone(t, launcher, 0)
		s.checkGone(t)
		// Only the private copy stays, without the boot files.
		if !holdsNames(s.copy, "init", "job", "launcher", probeCommand) {
			t.Fatal("unexpected files after the CLI was killed")
		}
		if os.RemoveAll(s.copy) != nil {
			t.Fatal("cannot remove the private copy")
		}
	})
	// replace puts a directory with a marker in the place of a private one.
	replace := func(t *testing.T, dir string) (marker, moved string) {
		t.Helper()
		moved, marker = filepath.Join(physicalTemp(t), "moved"), filepath.Join(dir, "marker")
		if os.Rename(dir, moved) != nil || os.Mkdir(dir, 0700) != nil || os.WriteFile(marker, []byte("kept"), 0600) != nil {
			t.Fatal("cannot replace the private directory")
		}
		return marker, moved
	}
	t.Run("replaced_copy", func(t *testing.T) {
		s := b.serve(t)
		marker, moved := replace(t, s.copy)
		defer os.RemoveAll(s.copy)
		if s.cmd.Process.Signal(os.Interrupt) != nil {
			t.Fatal("cannot interrupt the CLI")
		}
		s.ended(t, 1, jobCLILeftover)
		s.checkGone(t)
		checkKept(t, marker)
		// The boot files with their keys went away with the known files.
		if !holdsNames(moved) {
			t.Error("left private files in the moved copy")
		}
	})
	t.Run("replaced_boot", func(t *testing.T) {
		s := b.serve(t)
		marker, moved := replace(t, filepath.Join(s.copy, "boot"))
		defer os.RemoveAll(s.copy)
		trace := filepath.Join(physicalTemp(t), "started")
		if os.WriteFile(filepath.Join(s.copy, "boot/launcher"), []byte("#!/bin/sh\nprintf x >'"+trace+"'\n"), 0700) != nil {
			t.Fatal("cannot write another launcher")
		}
		// The client starts its job, but no launcher.
		code, stdout, stderr := s.client.command(t)
		checkJobRefused(t, code, stdout, stderr, "job failed")
		s.ended(t, 1, jobCLILeftover)
		s.checkGone(t)
		checkKept(t, marker)
		if _, err := os.Lstat(trace); !os.IsNotExist(err) {
			t.Error("started another launcher")
		}
		if !holdsNames(moved) {
			t.Error("left private files in the moved boot directory")
		}
	})
	t.Run("replaced_socket", func(t *testing.T) {
		s := b.serve(t)
		_, exited, _ := s.run(t)
		// The client already has its connections.
		if os.Remove(s.path()) != nil || os.WriteFile(s.path(), []byte("kept"), 0600) != nil {
			t.Fatal("cannot replace the socket")
		}
		defer os.RemoveAll(s.dir)
		<-exited
		// The helper reports the replacement as a failure of its own.
		s.ended(t, 1, jobCLILeftover)
		if data, err := os.ReadFile(s.path()); err != nil || string(data) != "kept" {
			t.Fatal("the CLI removed the replacement")
		}
	})
}
