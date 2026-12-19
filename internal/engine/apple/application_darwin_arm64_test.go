//go:build enginevm

package apple

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

func buildAPI(t *testing.T) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "api")
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", path, "./testdata/api")
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build API: %v\n%s", err, out)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type appFile struct {
	name string
	body []byte
}

func applicationImage(t *testing.T, private string, files []appFile, entry string) ([]string, string) {
	t.Helper()
	var layer bytes.Buffer
	w := tar.NewWriter(&layer)
	for _, f := range files {
		if err := w.WriteHeader(&tar.Header{Name: f.name, Typeflag: tar.TypeReg, Mode: 0600, Size: int64(len(f.body)), Format: tar.FormatUSTAR}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(f.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(private, "application")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	entries := []string{"application"}
	add := func(b []byte) string {
		name := fmt.Sprintf("%x", sha256.Sum256(b))
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, "application/"+name)
		return "sha256:" + name
	}
	id := add(layer.Bytes())
	config := []byte(fmt.Sprintf(`{"os":"linux","architecture":"arm64","config":{"User":"1001:1001","Entrypoint":[%q],"Env":["GOMAXPROCS=1"]},"rootfs":{"type":"layers","diff_ids":[%q]}}`, entry, id))
	pin := add([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",
"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d},
"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":%q,"size":%d}]}`, add(config), len(config), id, layer.Len())))
	return entries, pin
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
