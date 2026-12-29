//go:build enginevm

package apple

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// The job program needs only the standard library. Build it in a clean
// module, so its pins depend on this file and the Go toolchain alone.
//
//go:embed testdata/job/main.go
var jobSource []byte

const (
	jobPackage  = "./internal/engine/apple/testdata/job"
	jobExitCode = 43
	// The launcher exits on its own after 15 seconds.
	jobLifetime = 20 * time.Second
)

func compileJob(ctx context.Context) (program []byte, err error) {
	dir, err := os.MkdirTemp("", "job-build-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	source := filepath.Join(dir, jobPackage)
	if err := errors.Join(os.Mkdir(filepath.Join(dir, "tmp"), 0700), os.MkdirAll(source, 0700),
		os.WriteFile(filepath.Join(dir, "go.mod"), []byte(apiModule), 0600),
		os.WriteFile(filepath.Join(source, "main.go"), jobSource, 0600)); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := fixtureCompiler(ctx, dir, "job", jobPackage).Run(); err != nil {
		return nil, errors.Join(errors.New("cannot compile the job program"), err)
	}
	return os.ReadFile(filepath.Join(dir, "job"))
}

var compiledJob = sync.OnceValues(func() ([]byte, error) { return compileJob(context.Background()) })

func buildJob(t *testing.T) []byte {
	t.Helper()
	program, err := compiledJob()
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Clone(program)
}

func damage(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 1
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestJobImage(t *testing.T) {
	t.Setenv("GOFLAGS", "-invalid-fixture-flag")
	t.Setenv("GOWORK", "invalid-fixture-workspace")
	program, err := compileJob(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(program, buildJob(t)) || digest(program) != guest.JobSHA256 {
		t.Fatalf("unexpected job program %s, check the pinned toolchain", digest(program))
	}
	job := appFile{"job", program}
	api := []appFile{{"api", buildAPI(t)}, {"label", []byte("api")}}
	for _, tc := range []struct {
		name  string
		files []appFile
		entry string
	}{
		{"valid", []appFile{job}, "/job"},
		{"entrypoint", []appFile{job}, "/other"},
		{"program", []appFile{{"job", api[0].body}}, "/job"},
		{"extra", []appFile{job, {"extra", nil}}, "/job"},
		{"missing", nil, "/job"},
		{"config", []appFile{job}, "/job"},
		{"layer", []appFile{job}, "/job"},
		{"api as job", api, "/api"},
		{"job as api", []appFile{job}, "/job"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			entries, pin := applicationImage(t, dir, tc.files, tc.entry)
			want := guest.JobPin
			if tc.name == "job as api" {
				want = guest.ApplicationPin
			}
			if pin != want {
				if tc.name == "valid" {
					t.Fatalf("unexpected job image %s", pin)
				}
				// Present the other manifest under the approved name, so a
				// missing file can't explain the refusal.
				if err := os.Rename(filepath.Join(dir, entries[3]), filepath.Join(dir, "application", want[7:])); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.name {
			case "layer":
				damage(t, filepath.Join(dir, entries[1]))
			case "config":
				damage(t, filepath.Join(dir, entries[2]))
			}
			blobs := os.DirFS(filepath.Join(dir, "application"))
			var err error
			if tc.name == "job as api" {
				_, err = guest.LoadApplication(t.Context(), blobs, dir)
			} else {
				_, err = guest.LoadJobImage(t.Context(), blobs, dir)
			}
			if tc.name == "valid" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || errors.Is(err, os.ErrNotExist) {
				t.Fatalf("expected content rejection, got %v", err)
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) != 1 || files[0].Name() != "application" {
				t.Fatal("staging cleanup", err)
			}
		})
	}
}

// jobBoot is one prepared diskless VM for one run of the approved image.
// Its run method needs no test, so a Docker job can call it.
type jobBoot struct {
	dir, launcher string
	key           probe.JobKey
	control       control.Key
	starts        atomic.Int32
	launched      chan struct{} // Closes once the helper process runs.
	cmd           *exec.Cmd     // Read it only after launched closes.
}

// prepareJob does the slow work: it builds the guest files and packs them
// with fresh keys. A changed image keeps the approved name.
func prepareJob(t *testing.T, changed bool) *jobBoot {
	t.Helper()
	source := bootInputs(t)
	b := &jobBoot{dir: filepath.Join(t.TempDir(), "job"), key: probe.NewJobKey(), control: control.NewKey(), launched: make(chan struct{})}
	if err := os.Mkdir(b.dir, 0700); err != nil {
		t.Fatal(err)
	}
	entries, pin := applicationImage(t, b.dir, []appFile{{"job", buildJob(t)}}, "/job")
	if pin != guest.JobPin {
		t.Fatalf("unexpected job image %s, check the pinned toolchain", pin)
	}
	if changed {
		damage(t, filepath.Join(b.dir, entries[1]))
	}
	entries = append(entries, sampleImage(t, b.dir)...)
	entries = append(entries, copyKernel(t, source, b.dir, false)...)
	b.launcher = buildGuest(t, b.dir)
	keys := map[string][]byte{"boot-key": b.control[:], "job-key": b.key[:]}
	for name, key := range keys {
		if err := os.WriteFile(filepath.Join(b.dir, name), key, 0600); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, name)
	}
	packRamdisk(t, b.dir, append(entries, "init"))
	for name := range keys {
		if err := os.Remove(filepath.Join(b.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return b
}

// run boots the VM once. It returns a result only after the guest reported
// its cleanup and shut down, and the helper exited with status zero. On
// every path it waits for the helper before it removes the boot files.
func (b *jobBoot) run(ctx context.Context) (result guest.JobResult, err error) {
	if b.starts.Add(1) != 1 {
		return guest.JobResult{}, errors.New("the job boot was already used")
	}
	defer func() {
		if err = errors.Join(err, os.RemoveAll(b.dir)); err != nil {
			result = guest.JobResult{}
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, jobLifetime)
	defer cancel()
	conn, peer, err := jobSocket()
	if err != nil {
		return guest.JobResult{}, err
	}
	defer conn.Close()
	b.cmd = exec.CommandContext(ctx, b.launcher)
	b.cmd.Dir = b.dir
	b.cmd.Env = []string{"HOME=" + b.dir}
	b.cmd.ExtraFiles = []*os.File{peer}
	err = b.cmd.Start()
	// Only the helper may hold the guest end. Its exit must end the wire.
	peer.Close()
	if err != nil {
		return guest.JobResult{}, err
	}
	close(b.launched)
	result, err = b.converse(ctx, conn)
	if err != nil {
		cancel()
	}
	return result, errors.Join(err, b.cmd.Wait())
}

func (b *jobBoot) converse(ctx context.Context, conn net.Conn) (guest.JobResult, error) {
	result, err := probe.RequestJob(ctx, conn, &b.key, guest.JobPin)
	if err != nil {
		return guest.JobResult{}, err
	}
	client, err := control.Connect(ctx, conn, b.control)
	if err != nil {
		return guest.JobResult{}, err
	}
	defer client.Close()
	status, err := client.Status(ctx)
	if err != nil {
		return guest.JobResult{}, err
	}
	if status.Running != 0 || status.MemoryBytes == 0 || status.MemoryBytes > 512<<20 {
		return guest.JobResult{}, errors.New("unexpected guest state after the job")
	}
	return result, client.Shutdown(ctx)
}

func jobSocket() (net.Conn, *os.File, error) {
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, err
	}
	syscall.CloseOnExec(pair[0])
	syscall.CloseOnExec(pair[1])
	own, peer := os.NewFile(uintptr(pair[0]), "host"), os.NewFile(uintptr(pair[1]), "guest")
	conn, err := net.FileConn(own)
	own.Close()
	if err != nil {
		peer.Close()
		return nil, nil, err
	}
	return conn, peer, nil
}

// retired checks that one helper ran, that it is gone and that no boot
// file or key is left. Call it after run has returned.
func (b *jobBoot) retired(t *testing.T) {
	t.Helper()
	if b.starts.Load() != 1 {
		t.Fatal("unexpected number of starts", b.starts.Load())
	}
	if b.cmd == nil || b.cmd.ProcessState == nil {
		t.Fatal("the helper was not joined")
	}
	if err := syscall.Kill(b.cmd.Process.Pid, 0); err != syscall.ESRCH {
		t.Fatal("the helper is still there", err)
	}
	if _, err := os.Lstat(b.dir); !os.IsNotExist(err) {
		t.Fatal("the boot files are still there", err)
	}
}

// jobOutput computes the bytes that testdata/job writes, without running it.
func jobOutput() guest.JobResult {
	stream := func(size int, seed uint32) []byte {
		data := make([]byte, size)
		for i := range data {
			seed = seed*1664525 + 1013904223
			data[i] = byte(seed >> 24)
		}
		return data
	}
	want := guest.JobResult{Stdout: stream(3<<16+7, 1), Stderr: stream(2<<16+5, 2), ExitCode: jobExitCode}
	copy(want.Stdout, "linux/arm64 pid 1 uid 1001\n")
	return want
}

func TestGuestJob(t *testing.T) {
	refused := func(t *testing.T, result guest.JobResult, err error) {
		t.Helper()
		if err == nil || result.Stdout != nil || result.Stderr != nil || result.ExitCode != 0 {
			t.Fatal("got a result from a failed boot", err)
		}
	}
	t.Run("exit", func(t *testing.T) {
		b := prepareJob(t, false)
		began := time.Now()
		got, err := b.run(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("one boot, job and shutdown in %s", time.Since(began))
		want := jobOutput()
		if got.ExitCode != want.ExitCode || !bytes.Equal(got.Stdout, want.Stdout) || !bytes.Equal(got.Stderr, want.Stderr) {
			t.Fatalf("exit %d with %d and %d bytes", got.ExitCode, len(got.Stdout), len(got.Stderr))
		}
		b.retired(t)
		if result, err := b.run(t.Context()); err == nil || result.Stdout != nil {
			t.Fatal("ran the same boot again")
		}
	})
	t.Run("changed_image", func(t *testing.T) {
		b := prepareJob(t, true)
		result, err := b.run(t.Context())
		refused(t, result, err)
		b.retired(t)
		// The launcher uses this status when guest init reports a failure.
		if code := b.cmd.ProcessState.ExitCode(); code != 4 {
			t.Fatal("the guest did not refuse the image", code)
		}
	})
	for _, name := range []string{"canceled", "lost_helper"} {
		t.Run(name, func(t *testing.T) {
			b := prepareJob(t, false)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				select {
				case <-b.launched:
				case <-ctx.Done():
					return
				}
				if name == "canceled" {
					cancel()
				} else {
					b.cmd.Process.Kill()
				}
			}()
			result, err := b.run(ctx)
			refused(t, result, err)
			if name == "canceled" && !errors.Is(err, context.Canceled) {
				t.Fatal("unexpected reason", err)
			}
			cancel()
			<-stopped
			b.retired(t)
		})
	}
}
