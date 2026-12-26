//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStatusBundle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	physical := func(path string) string {
		t.Helper()
		if !filepath.IsAbs(path) {
			t.Fatal("expected absolute trial path")
		}
		p, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	kernel := physical(os.Getenv("STACKFORK_VM_INPUTS"))
	formatter := physical(os.Getenv("STACKFORK_VM_MKE2FS"))
	work := physical(t.TempDir())
	dir := filepath.Join(work, "status build")
	const script = "../../../scripts/build-guest-trial.sh"
	if err := exec.CommandContext(ctx, script, "--status", dir).Run(); err == nil {
		t.Fatal("built without a formatter")
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatal("created output before validating arguments")
	}
	build := exec.CommandContext(ctx, script, "--status", dir, formatter)
	build.Env = append(os.Environ(), "GOFLAGS=-bad-build-canary", "GOWORK=invalid-workspace")
	var diagnostics bytes.Buffer
	build.Stderr = &diagnostics
	if out, err := build.Output(); err != nil || string(out) != "verified local status files\n" {
		t.Fatalf("build status trial: %v %s\n%s", err, out, diagnostics.String())
	}
	if _, err := os.Lstat(filepath.Join(dir, "api")); !os.IsNotExist(err) {
		t.Fatal("included API in status build")
	}
	run := func(t *testing.T, code int, want string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "stackfork-guest"), args...)
		cmd.Dir, cmd.Env = work, []string{}
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || string(out) != want {
			t.Fatalf("status input check: %v %q", err, out)
		}
	}
	const check = "check-status-inputs"
	const usage = "usage: stackfork-guest check-status-inputs [-boot-inputs DIR]\n"
	const refused = "invalid status trial inputs\n"
	run(t, 0, "verified local status files\n", check)
	run(t, 0, "verified status boot inputs\n", check, "-boot-inputs", kernel)
	run(t, 1, refused, check, "-boot-inputs", work)
	run(t, 2, usage, check, "-boot-inputs", kernel, "-boot-inputs", kernel)
	run(t, 2, usage, "check", work, dir)
	run(t, 2, usage, "probe", "-boot-inputs", kernel, work, dir)
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"init", "launcher", "status", "blank.img"} {
		t.Run(strings.TrimSuffix(name, ".img"), func(t *testing.T) {
			file := filepath.Join(dir, name)
			saved := file + ".saved"
			must(t, os.Rename(file, saved))
			run(t, 1, refused, check)
			must(t, os.Symlink(saved, file))
			run(t, 1, refused, check)
			must(t, os.Remove(file))
			data, err := os.ReadFile(saved)
			must(t, err)
			data[len(data)-1] ^= 1
			must(t, os.WriteFile(file, data, 0600))
			run(t, 1, refused, check)
			if name == "status" {
				must(t, os.WriteFile(file, buildAPI(t), 0700))
				run(t, 1, refused, check)
			}
			must(t, os.Rename(saved, file))
			run(t, 0, "verified local status files\n", check)
		})
	}
}
