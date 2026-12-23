//go:build enginevm

package apple

import (
	"context"
	"errors"
	"fmt"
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
	if len(kernelFiles(false)) != 6 || len(kernelFiles(true)) != 14 {
		t.Fatal("missing guest boot files")
	}
}
