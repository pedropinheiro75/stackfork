//go:build enginevm

package apple

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

func applicationImage(t *testing.T, private string, files []appFile, entry string) ([]string, string) {
	t.Helper()
	entries, pin, err := writeImage(private, "application", files, entry)
	if err != nil {
		t.Fatal(err)
	}
	return entries, pin
}

func sampleImage(t *testing.T, private string) []string {
	t.Helper()
	entries, err := writeSample(private)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func packApplication(t *testing.T, dir string) []string {
	t.Helper()
	files := []appFile{{"api", buildAPI(t)}, {"label", []byte("api")}}
	entries, pin := applicationImage(t, dir, files, "/api")
	if pin != guest.ApplicationPin {
		t.Fatalf("unexpected API image %s, check the pinned toolchain", pin)
	}
	return entries
}

func TestApplicationImage(t *testing.T) {
	api := appFile{"api", buildAPI(t)}
	label := appFile{"label", []byte("api")}
	valid := []appFile{api, label}
	for _, tc := range []struct {
		name  string
		files []appFile
		entry string
	}{
		{"valid", valid, "/api"},
		{"entrypoint", valid, "/other"},
		{"executable", []appFile{{"api", []byte("other")}, label}, "/api"},
		{"label", []appFile{api, {"label", []byte("other")}}, "/api"},
		{"extra", []appFile{api, label, {"extra", nil}}, "/api"},
		{"missing", []appFile{api}, "/api"},
		{"duplicate", []appFile{api, label, label}, "/api"},
		{"alias", []appFile{{"./api", api.body}, label}, "/api"},
		{"corrupt layer", valid, "/api"},
		{"corrupt config", valid, "/api"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			entries, pin := applicationImage(t, dir, tc.files, tc.entry)
			if pin != guest.ApplicationPin {
				// Supply the changed manifest under the expected name so
				// rejection cannot be explained by a missing file.
				if err := os.Rename(filepath.Join(dir, entries[3]), filepath.Join(dir, "application", guest.ApplicationPin[7:])); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "corrupt layer" || tc.name == "corrupt config" {
				i := 1
				if tc.name == "corrupt config" {
					i = 2
				}
				path := filepath.Join(dir, entries[i])
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				b[len(b)/2] ^= 1
				if err := os.WriteFile(path, b, 0600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := guest.LoadApplication(t.Context(), os.DirFS(filepath.Join(dir, "application")), dir)
			if tc.name == "valid" {
				if err != nil || pin != guest.ApplicationPin {
					t.Fatalf("unexpected image %s: %v", pin, err)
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
