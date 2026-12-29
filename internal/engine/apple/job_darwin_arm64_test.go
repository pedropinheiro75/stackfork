//go:build enginevm

package apple

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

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

// prepareJob builds the guest files and packs them the way the product does. A
// changed image keeps the approved name.
func prepareJob(t *testing.T, changed bool) *jobBoot {
	t.Helper()
	kernel, bundle := bootInputs(t), physicalTemp(t)
	if err := os.Chmod(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "job"), buildJob(t), 0700); err != nil {
		t.Fatal(err)
	}
	buildGuest(t, bundle)
	pins := [...]string{initPin, launcherPin}
	defer func() { initPin, launcherPin = pins[0], pins[1] }()
	for name, pin := range map[string]*string{"init": &initPin, "launcher": &launcherPin} {
		data, err := os.ReadFile(filepath.Join(bundle, name))
		if err != nil {
			t.Fatal(err)
		}
		*pin = digest(data)
	}
	image := writeJobImage
	if changed {
		// Only the copy in the archive changes, so that the guest has to see it.
		image = func(boot *jobDir, program []byte) ([]appFile, error) {
			entries, err := writeJobImage(boot, program)
			if err == nil {
				entries[1].body[len(entries[1].body)/2] ^= 1
			}
			return entries, err
		}
	}
	files, err := openJobDir(bundle)
	if err != nil {
		t.Fatal(err)
	}
	defer files.close()
	b, err := packJob(t.Context(), files, kernel, image)
	if err != nil {
		t.Fatal("cannot prepare the job, check the pinned toolchain", err)
	}
	return b
}

// retired checks that one launcher ran, that it is gone and that no boot
// file or key is left. Call it after run has returned.
func (b *jobBoot) retired(t *testing.T) {
	t.Helper()
	if b.starts.Load() != 1 {
		t.Fatal("unexpected number of starts", b.starts.Load())
	}
	if b.cmd == nil || b.cmd.ProcessState == nil {
		t.Fatal("the launcher was not joined")
	}
	if err := syscall.Kill(b.cmd.Process.Pid, 0); err != syscall.ESRCH {
		t.Fatal("the launcher is still there", err)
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

func checkNoJobResult(t *testing.T, result guest.JobResult, err error) {
	t.Helper()
	if err == nil || result.Stdout != nil || result.Stderr != nil || result.ExitCode != 0 {
		t.Fatal("got a result from a failed boot", err != nil) // The reason can have a path.
	}
}

// TestJobBootIdentity changes the packed files after their checks. A changed
// boot never starts a launcher, and a late change never gives a result.
func TestJobBootIdentity(t *testing.T) {
	// other writes a launcher that leaves a trace.
	other := func(t *testing.T, path string) (trace string) {
		t.Helper()
		trace = filepath.Join(physicalTemp(t), "started")
		if os.WriteFile(path, []byte("#!/bin/sh\nprintf x >'"+trace+"'\n"), 0700) != nil {
			t.Fatal("cannot write another launcher")
		}
		return trace
	}
	swap := func(t *testing.T, b *jobBoot) (moved string) {
		t.Helper()
		moved = b.dir + "-moved"
		if os.Rename(b.dir, moved) != nil || os.Mkdir(b.dir, 0700) != nil {
			t.Fatal("cannot replace the boot directory")
		}
		return moved
	}
	for name, change := range map[string]func(t *testing.T, b *jobBoot) (trace string){
		"directory": func(t *testing.T, b *jobBoot) string {
			swap(t, b)
			return other(t, filepath.Join(b.dir, "launcher"))
		},
		"launcher": func(t *testing.T, b *jobBoot) string {
			path := filepath.Join(b.dir, "launcher")
			if os.Remove(path) != nil {
				t.Fatal("cannot remove the launcher")
			}
			return other(t, path)
		},
		"launcher_content": func(t *testing.T, b *jobBoot) string { return other(t, filepath.Join(b.dir, "launcher")) },
		"kernel":           func(t *testing.T, b *jobBoot) string { damage(t, filepath.Join(b.dir, "Image")); return "" },
		"archive": func(t *testing.T, b *jobBoot) string {
			path := filepath.Join(b.dir, "initrd")
			data, err := os.ReadFile(path)
			if err != nil || os.Remove(path) != nil || os.WriteFile(path, data, 0600) != nil {
				t.Fatal("cannot replace the archive")
			}
			return ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := prepareJob(t, false)
			trace := change(t, b)
			result, err := b.run(t.Context())
			checkNoJobResult(t, result, err)
			if b.cmd.Process != nil {
				t.Error("started a launcher from changed boot files")
			}
			if _, err := os.Lstat(trace); trace != "" && !os.IsNotExist(err) {
				t.Error("started another launcher")
			}
		})
	}
	t.Run("discard", func(t *testing.T) {
		b := prepareJob(t, false)
		moved := swap(t, b)
		marker := filepath.Join(b.dir, "marker")
		writeTrialFile(t, marker, []byte("kept"))
		if !errors.Is(b.discard(), errJobReplaced) {
			t.Error("did not report the replaced boot directory")
		}
		checkKept(t, marker)
		if !holdsNames(moved) {
			t.Error("left private files in the moved boot directory")
		}
	})
	t.Run("late", func(t *testing.T) {
		b := prepareJob(t, false)
		swapped := make(chan struct{})
		marker := filepath.Join(b.dir, "marker")
		go func() {
			defer close(swapped)
			<-b.launched
			os.Rename(b.dir, b.dir+"-moved")
			os.Mkdir(b.dir, 0700)
			os.WriteFile(marker, []byte("kept"), 0600)
		}()
		result, err := b.run(t.Context())
		<-swapped
		checkNoJobResult(t, result, err)
		if !errors.Is(err, errJobReplaced) {
			t.Error("did not report the replaced boot directory")
		}
		checkKept(t, marker)
	})
	// The guest ignores a zero after the end of the archive, and the file keeps
	// its identity. Only its contents show the change.
	t.Run("late_content", func(t *testing.T) {
		b := prepareJob(t, false)
		written := make(chan error, 1)
		go func() {
			<-b.launched
			file, err := os.OpenFile(filepath.Join(b.dir, "initrd"), os.O_WRONLY|os.O_APPEND, 0)
			if err == nil {
				_, err = file.Write([]byte{0})
				err = errors.Join(err, file.Close())
			}
			written <- err
		}()
		result, err := b.run(t.Context())
		if <-written != nil {
			t.Fatal("cannot change the archive")
		}
		checkNoJobResult(t, result, err)
		if !errors.Is(err, errJobReplaced) {
			t.Error("did not report the changed archive")
		}
	})
	t.Run("canceled_before", func(t *testing.T) {
		dir, err := makeJobDir("sf-job-test-")
		if err != nil {
			t.Fatal("cannot create the bundle directory")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := packJob(ctx, dir, bootInputs(t), writeJobImage); !errors.Is(err, context.Canceled) || !holdsNames(dir.dir) {
			t.Error("packed a boot for a canceled call")
		}
		if dir.remove() != nil {
			t.Error("cannot remove the empty directory")
		}
	})
}

func TestGuestJob(t *testing.T) {
	refused := checkNoJobResult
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
		if result, err := b.run(t.Context()); !errors.Is(err, errJobUsed) || result.Stdout != nil {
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
