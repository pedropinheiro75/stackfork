//go:build enginevm && enginecli

package apple

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

const helloCLIRefused = "stackfork: guest job endpoint not started. Check the bundle, its SHA-256, the boot inputs and the image files\n"

// approve builds a bundle that differs from the real one only in the digests of
// the image. The command line doesn't change, because the CLI has none of them.
func (b *builtJob) approve(t *testing.T, program []byte) *builtJob {
	t.Helper()
	image := writeHelloImage(t, physicalTemp(t), program)
	changed := *b
	changed.blobs = image.dir
	changed.bundle = copyJobFiles(t, b.bundle, "job", "launcher")
	build := func(name, flags, source string, args ...string) string {
		t.Helper()
		path := filepath.Join(changed.bundle, name)
		cmd := exec.CommandContext(t.Context(), b.goTool, append(append([]string{"build", "-trimpath", "-buildvcs=false", "-ldflags=" + flags, "-o", path}, args...), source)...)
		cmd.Env = b.env
		if name == "init" {
			cmd.Env = append(slices.Clone(b.env), "GOOS=linux", "GOARCH=arm64")
		}
		if cmd.Run() != nil || os.Chmod(path, 0700) != nil {
			t.Fatal("cannot build", name)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal("missing", name)
		}
		return digest(data)
	}
	launcher, err := os.ReadFile(filepath.Join(changed.bundle, "launcher"))
	if err != nil {
		t.Fatal("missing the launcher")
	}
	const apple = "github.com/pedropinheiro75/stackfork/internal/engine/apple"
	init := build("init", image.linkFlags(), "./testdata/init")
	changed.pin = build(probeCommand, "-X main.workload=job -X "+apple+".initPin="+init+" -X "+apple+".launcherPin="+digest(launcher)+image.linkFlags(),
		"../../../cmd/stackfork-guest", "-tags", "enginevm")
	return &changed
}

// TestBuiltDockerHello runs `docker run --rm hello-world` with the installed
// client against the ordinary Stackfork executable. A small test program takes
// the place of the official one, so this is no evidence for that image.
func TestBuiltDockerHello(t *testing.T) {
	const output = "Hello from the test\n"
	official := newBuiltJob(t)
	b := official.approve(t, helloWrites(output, "", 0))
	delivered := func(t *testing.T, s *jobSession) {
		t.Helper()
		code, stdout, stderr := s.client.command(t)
		if code != 0 || string(stdout) != output || len(stderr) != 0 {
			t.Fatalf("exit %d with %d and %d bytes", code, len(stdout), len(stderr))
		}
		s.ended(t, 0, "")
		s.removed(t)
	}
	t.Run("refused", func(t *testing.T) {
		refuse := func(name string, b builtJob) {
			t.Helper()
			s := b.start(t, b.bundle, b.pin, b.kernel)
			t.Log("the CLI must refuse", name)
			s.ended(t, 1, helloCLIRefused)
		}
		// The bundle of the real build, with the image of this test.
		other := *official
		other.blobs = b.blobs
		refuse("another image", other)
		names, err := os.ReadDir(b.blobs)
		if err != nil || len(names) != 3 {
			t.Fatal("missing the image files")
		}
		for _, entry := range names {
			changed := *b
			changed.blobs = copyJobFiles(t, b.blobs, names[0].Name(), names[1].Name(), names[2].Name())
			damage(t, filepath.Join(changed.blobs, entry.Name()))
			refuse("a changed file", changed)
		}
		link := filepath.Join(physicalTemp(t), "link")
		if os.Symlink(b.blobs, link) != nil {
			t.Fatal("cannot link the image files")
		}
		linked := *b
		linked.blobs = link
		refuse("a linked directory", linked)
	})
	t.Run("exit", func(t *testing.T) {
		source := *b
		names, err := os.ReadDir(b.blobs)
		if err != nil || len(names) != 3 {
			t.Fatal("missing the image files")
		}
		source.blobs = copyJobFiles(t, b.blobs, names[0].Name(), names[1].Name(), names[2].Name())
		s := source.serve(t)
		// The checked bytes count from here on, not the files.
		for _, entry := range names {
			damage(t, filepath.Join(source.blobs, entry.Name()))
		}
		delivered(t, s)
		if code, stdout, _ := s.client.command(t); code == 0 || len(stdout) != 0 {
			t.Fatal("repeated the program", code, len(stdout))
		}
	})
	t.Run("wrong_request", func(t *testing.T) {
		s := b.serve(t)
		for _, args := range [][]string{
			{"hello-world:latest"}, {"docker.io/library/hello-world"}, {"hello-world@sha256:" + strings.Repeat("1", 64)},
			{jobReference}, {"hello-world", "/hello"}, {"--env", "A=1", "hello-world"},
		} {
			cmd, stdout, stderr := s.client.docker(t)
			cmd.Args = append(cmd.Args[:len(cmd.Args)-1], args...)
			cmd.Run()
			checkJobRefused(t, cmd.ProcessState.ExitCode(), stdout.Bytes(), stderr.Bytes(), "unsupported container options or image")
		}
		// None of them used up the endpoint.
		delivered(t, s)
	})
	t.Run("failed_exec", func(t *testing.T) {
		s := official.approve(t, helloText("not a program\n")).serve(t)
		code, stdout, stderr := s.client.command(t)
		checkJobRefused(t, code, stdout, stderr, "job failed")
		s.ended(t, 1, jobCLIUnconfirmed)
		s.removed(t)
	})
	endless := official.approve(t, helloWords([]uint32{0x14000000}, "")) // b .
	t.Run("interrupted", func(t *testing.T) {
		s := endless.serve(t)
		client, exited, launcher := s.run(t)
		if s.cmd.Process.Signal(syscall.SIGTERM) != nil {
			t.Fatal("cannot stop the CLI")
		}
		s.ended(t, 1, jobCLIUnconfirmed)
		gone(t, launcher, 0)
		gone(t, s.helper, 0)
		<-exited
		if code := client.ProcessState.ExitCode(); code != 125 {
			t.Error("the client of a stopped program got another result", code)
		}
		s.removed(t)
	})
	t.Run("killed_client", func(t *testing.T) {
		s := endless.serve(t)
		client, exited, launcher := s.run(t)
		if client.Process.Kill() != nil {
			t.Fatal("cannot kill the Docker client")
		}
		<-exited
		s.ended(t, 1, jobCLIUnconfirmed)
		gone(t, launcher, 0)
		s.removed(t)
	})
}
