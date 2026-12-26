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
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(apiModule), 0600); err != nil {
		t.Fatal(err)
	}
	const pkg = "apple/testdata/status"
	for _, name := range []string{
		pkg + "/main_linux_arm64.go", pkg + "/session.go",
		"buildstatus/record.go", "buildstatus/reply.go",
		"buildstatus/store_unix.go", "buildstatus/serve_unix.go",
	} {
		src := filepath.Join("..", name)
		if info, err := os.Lstat(src); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("expected a regular source file at %s", src)
		}
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(dir, "internal/engine", name)
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := fixtureCompiler(ctx, dir, "status", "./internal/engine/"+pkg)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build status: %v\n%s", err, output)
	}
	program, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		t.Fatal(err)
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
