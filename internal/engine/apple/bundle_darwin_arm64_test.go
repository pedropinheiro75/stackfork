//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
)

const bundleRefusal = "guest boot files do not match the trial build\n"

func checkBuiltBundle(t *testing.T, root, base string, port int) {
	t.Helper()
	work, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	kernel, err := filepath.EvalSymlinks(os.Getenv("STACKFORK_VM_INPUTS"))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(work, "trial build")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "../../../scripts/build-guest-trial.sh", dir)
	build.Env = append(os.Environ(), "GOFLAGS=-bad-build-canary", "GOWORK=invalid-workspace")
	if data, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build trial: %v %s", err, data)
	}
	if err := exec.CommandContext(ctx, "../../../scripts/build-guest-trial.sh", dir).Run(); err == nil {
		t.Fatal("overwrote an existing build")
	}
	run := func(source string, valid bool) {
		t.Helper()
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "stackfork-guest"), "check", "-boot-inputs", source, root, base)
		cmd.Dir = work
		cmd.Env = []string{}
		out, err := cmd.CombinedOutput()
		want := fmt.Sprintf("verified guest boot files\nprepared api on 127.0.0.1:%d\n", port)
		if valid {
			if err != nil || string(out) != want {
				t.Fatalf("verified bundle: %v %q", err, out)
			}
		} else if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || string(out) != bundleRefusal {
			t.Fatalf("expected boot refusal, got %v %q", err, out)
		}
	}
	run(kernel, true)
	run(work, false)
	// Keep every other pinned input valid while changing one disk module.
	modules := filepath.Join(work, "modules")
	if err := os.Mkdir(modules, 0700); err != nil {
		t.Fatal(err)
	}
	for name, pin := range kernelFiles(true) {
		data, err := pinnedFile(kernel, name, pin)
		if err != nil {
			t.Fatal(err)
		}
		if name == "ext4.ko" {
			data[0] ^= 1
		}
		if err := os.WriteFile(filepath.Join(modules, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	run(modules, false)
	for _, name := range []string{"init", "launcher", "api"} {
		path := filepath.Join(dir, name)
		if err := os.Rename(path, path+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("changed"), 0700); err != nil {
			t.Fatal(err)
		}
		run(kernel, false)
		if err := os.Rename(path+".saved", path); err != nil {
			t.Fatal(err)
		}
	}
	run(kernel, true)
}

func TestPinnedBootFile(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := "Image"
	path := filepath.Join(dir, name)
	data := []byte("kernel")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if b, err := pinnedFile(dir, name, digest(data)); err != nil || string(b) != "kernel" {
		t.Fatal("lost verified bytes", err)
	}
	reject := func(name, pin string) {
		t.Helper()
		if b, err := pinnedFile(dir, name, pin); !errors.Is(err, errBootFile) || b != nil {
			t.Fatal("accepted invalid file", name)
		}
		if _, err := streamPinned(dir, name, pin, io.Discard); !errors.Is(err, errBootFile) {
			t.Fatal("streamed invalid input", name, err)
		}
	}
	reject(name, digest([]byte("other")))
	if err := os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	reject(name+".link", digest(data))
	if err := os.Truncate(path, 64<<20+1); err != nil {
		t.Fatal(err)
	}
	if _, err := boundedFile(path, false, 64<<20); !errors.Is(err, composeplan.ErrIdentity) {
		t.Fatal("accepted oversized kernel file")
	}
	reject(name, digest(data))
	if len(kernelFiles(false)) != 6 || len(kernelFiles(true)) != 14 {
		t.Fatal("missing guest boot files")
	}
}

type bootSink struct {
	data bytes.Buffer
	max  int
}

func (s *bootSink) Write(p []byte) (int, error) {
	if len(p) > s.max {
		return 0, io.ErrShortWrite
	}
	return s.data.Write(p)
}

func TestStreamBootFile(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := "Image"
	data := bytes.Repeat([]byte("a kernel block"), 10001)
	pin := digest(data)
	if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
		t.Fatal(err)
	}
	sink := &bootSink{max: 64 << 10}
	if n, err := streamPinned(dir, name, pin, sink); err != nil || n != int64(len(data)) || !bytes.Equal(sink.data.Bytes(), data) {
		t.Fatal("lost or oversized chunk", n, err)
	}
	if _, err := streamPinned(dir, name, pin, &bootSink{}); !errors.Is(err, errBootFile) {
		t.Fatal("lost write failure", err)
	}
	dst := t.TempDir()
	path := filepath.Join(dst, name)
	if err := stageKernel(dir, dst, name, digest(nil)); !errors.Is(err, errBootFile) {
		t.Fatal("accepted changed kernel", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("failed copy remains")
	}
	if err := stageKernel(dir, dst, name, pin); err != nil {
		t.Fatal(err)
	}
	if err := stageKernel(dir, dst, name, pin); !errors.Is(err, os.ErrExist) {
		t.Fatal("overwrote staged kernel", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
		t.Fatal("changed staged bytes", err)
	}
}
