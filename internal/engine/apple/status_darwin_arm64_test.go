//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// Keep the Linux program independent of the launcher and the Docker fixture.
// Copy only the named sources from this trusted checkout into a clean module.
func buildStatus(t *testing.T) []byte {
	t.Helper()
	return compileStatus(t, "apple/testdata/status", "main_linux_arm64.go", "session.go")
}

// The two entry points use the same storage and reply code. Build each in
// its own module so the Docker adapter never enters the guest image.
func compileStatus(t *testing.T, pkg string, files ...string) []byte {
	t.Helper()
	dir := t.TempDir()
	if os.Mkdir(filepath.Join(dir, "tmp"), 0700) != nil {
		t.Fatal("cannot create the compiler's temporary directory")
	}
	writeTrialFile(t, filepath.Join(dir, "go.mod"), []byte(apiModule))
	sources := []string{
		"buildstatus/record.go", "buildstatus/reply.go",
		"buildstatus/store_unix.go", "buildstatus/serve_unix.go",
	}
	for _, file := range files {
		sources = append(sources, filepath.Join(pkg, file))
	}
	for _, name := range sources {
		src := filepath.Join("..", name)
		if info, err := os.Lstat(src); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("expected a regular source file at %s", src)
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal("cannot read a status source")
		}
		dst := filepath.Join(dir, "internal/engine", name)
		if os.MkdirAll(filepath.Dir(dst), 0700) != nil {
			t.Fatal("cannot create a status source directory")
		}
		writeTrialFile(t, dst, data)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := fixtureCompiler(ctx, dir, "status", "./internal/engine/"+pkg)
	if cmd.Run() != nil {
		t.Fatal("cannot compile the status program", cmd.ProcessState.ExitCode())
	}
	program, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		t.Fatal("cannot read the status program")
	}
	return program
}

func TestStatusImage(t *testing.T) {
	if buildstatus.SeriesLimit != relay.SeriesLimit {
		t.Fatal("status read budget differs from the relay")
	}
	if buildstatus.SeriesLimit != guest.RestoredReads {
		t.Fatal("status read budget differs from the supervisor")
	}
	t.Setenv("GOFLAGS", "-invalid-fixture-flag")
	t.Setenv("GOWORK", "invalid-fixture-workspace")
	program := buildStatus(t)
	if !bytes.Equal(program, buildStatus(t)) || digest(program) != guest.StatusSHA256 {
		t.Fatal("unexpected status program, check the pinned toolchain")
	}
	status := appFile{"status", program}
	label := appFile{"label", []byte("status")}
	valid := []appFile{status, label}
	api := []appFile{{"api", buildAPI(t)}, {"label", []byte("api")}}
	for _, tc := range []struct {
		name  string
		files []appFile
		entry string
	}{
		{"valid", valid, "/status"},
		{"entrypoint", valid, "/api"},
		{"program", []appFile{{"status", api[0].body}, label}, "/status"},
		{"label", []appFile{status, api[1]}, "/status"},
		{"extra", []appFile{status, label, {"extra", nil}}, "/status"},
		{"order", []appFile{label, status}, "/status"},
		{"config", valid, "/status"},
		{"layer", valid, "/status"},
		{"api as status", api, "/api"},
		{"status as api", valid, "/status"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			entries, pin := applicationImage(t, dir, tc.files, tc.entry)
			want := guest.StatusPin
			switch tc.name {
			case "api as status":
				if pin != guest.ApplicationPin {
					t.Fatal("swap requires the pinned API image")
				}
			case "status as api":
				if pin != guest.StatusPin {
					t.Fatal("swap requires the pinned status image")
				}
				want = guest.ApplicationPin
			}
			if pin != want {
				// Present a real manifest under the expected name so a
				// missing file cannot explain a refusal.
				if err := os.Rename(filepath.Join(dir, entries[3]), filepath.Join(dir, "application", want[7:])); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "layer" || tc.name == "config" {
				index := 1
				if tc.name == "config" {
					index = 2
				}
				path := filepath.Join(dir, entries[index])
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				b[len(b)/2] ^= 1
				if err := os.WriteFile(path, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			blobs := os.DirFS(filepath.Join(dir, "application"))
			var err error
			if tc.name == "status as api" {
				_, err = guest.LoadApplication(t.Context(), blobs, dir)
			} else {
				err = guest.VerifyStatusImage(t.Context(), blobs, dir)
			}
			if tc.name == "valid" {
				if err != nil || pin != want {
					t.Fatalf("status image %s: %v", pin, err)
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
