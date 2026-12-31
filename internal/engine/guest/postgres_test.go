//go:build linux || darwin

package guest

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func postgresFixture(t *testing.T, files map[string]string) (fstest.MapFS, string, string) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	sums := make(map[string]string)
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(data)), Format: tar.FormatUSTAR}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		sums[name] = fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	blobs := fstest.MapFS{}
	add := func(kind string, b []byte) (string, string) {
		sum := fmt.Sprintf("%x", sha256.Sum256(b))
		blobs[sum] = &fstest.MapFile{Data: b}
		return "sha256:" + sum, fmt.Sprintf(`{"mediaType":"application/vnd.oci.image.%s","digest":"sha256:%s","size":%d}`, kind, sum, len(b))
	}
	diff, layer := add("layer.v1.tar", buf.Bytes())
	_, config := add("config.v1+json", fmt.Appendf(nil, `{"os":"linux","architecture":"arm64","rootfs":{"type":"layers","diff_ids":[%q]}}`, diff))
	pin, _ := add("manifest.v1+json", fmt.Appendf(nil, `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","config":%s,"layers":[%s]}`, config, layer))
	inventory, err := json.Marshal(sums)
	if err != nil {
		t.Fatal(err)
	}
	return blobs, pin, fmt.Sprintf("%x", sha256.Sum256(inventory))
}

func emptyPostgresDir(t *testing.T, dir string) {
	t.Helper()
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected staging residue in %s: %v %v", dir, entries, err)
	}
}

func TestPostgresBase(t *testing.T) {
	scratch, parent := t.TempDir(), t.TempDir()
	blobs, pin, sum := postgresFixture(t, map[string]string{"bin/db": "binary", "share/db/init": "schema"})
	if sum != "449ea9c8930945ec989a9eb6ef1497299e5c2f91c111b818489cde8ec2974cf3" {
		t.Fatal("unexpected fixture inventory", sum)
	}
	stage := func() string {
		root, err := stagePostgresBase(t.Context(), blobs, scratch, parent, pin, sum)
		if err != nil || filepath.Dir(root) != parent {
			t.Fatal(root, err)
		}
		emptyPostgresDir(t, scratch)
		return root
	}
	first, second := stage(), stage()
	if err := os.RemoveAll(first); err != nil {
		t.Fatal(err)
	}
	for name, mode := range map[string]os.FileMode{".": 0700, "bin": 0755, "share": 0755, "share/db": 0755, "etc": 0755} {
		if info, err := os.Lstat(filepath.Join(second, name)); err != nil || info.Mode() != os.ModeDir|mode {
			t.Fatalf("%s: %v %v", name, info, err)
		}
	}
	for name, want := range map[string]string{
		"bin/db": "binary", "share/db/init": "schema",
		"etc/passwd": "postgres:x:1001:1001:PostgreSQL:/data:/bin/false\n",
		"etc/group":  "postgres:x:1001:\n",
	} {
		path := filepath.Join(second, name)
		if info, err := os.Lstat(path); err != nil || info.Mode() != 0444 {
			t.Fatalf("%s: %v %v", name, info, err)
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("%s: %q %v", name, got, err)
		}
	}
}

func TestPostgresBaseRefusals(t *testing.T) {
	scratch, parent := t.TempDir(), t.TempDir()
	rejected := func(path string, err error) {
		t.Helper()
		if path != "" || err == nil {
			t.Fatal("accepted invalid base", path)
		}
		emptyPostgresDir(t, scratch)
		emptyPostgresDir(t, parent)
	}
	blobs, pin, sum := postgresFixture(t, map[string]string{"bin/db": "binary", "share/db/init": "schema"})
	rejected(StagePostgresBase(t.Context(), blobs, scratch, parent))
	for _, files := range []map[string]string{
		{"bin/db": "binary"},
		{"bin/db": "binary", "share/db/init": "changed"},
		{"bin/db": "binary", "share/db/init": "schema", "extra": "file"},
	} {
		src, manifest, _ := postgresFixture(t, files)
		rejected(stagePostgresBase(t.Context(), src, scratch, parent, manifest, sum))
	}
	src, manifest, inventory := postgresFixture(t, map[string]string{"etc/passwd": "from image"})
	rejected(stagePostgresBase(t.Context(), src, scratch, parent, manifest, inventory))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	path, err := stagePostgresBase(ctx, blobs, scratch, parent, pin, sum)
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	rejected(path, err)
	blobs[pin[7:]].Data[0] ^= 1
	rejected(stagePostgresBase(t.Context(), blobs, scratch, parent, pin, sum))
}
