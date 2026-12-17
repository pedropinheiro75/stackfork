//go:build enginevm

package apple

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// sampleImage packs only synthetic data. The guest carries its own manifest
// pin and never takes a digest, path or command from the test launcher.
func sampleImage(t *testing.T, private string) []string {
	t.Helper()
	const content = "from the verified layer"
	var layer bytes.Buffer
	w := tar.NewWriter(&layer)
	if err := w.WriteHeader(&tar.Header{
		Name: "sample", Typeflag: tar.TypeReg, Mode: 0600,
		Size: int64(len(content)), Format: tar.FormatUSTAR,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	dir := filepath.Join(private, "blobs")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	entries := []string{"blobs"}
	add := func(data []byte) string {
		name := fmt.Sprintf("%x", sha256.Sum256(data))
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, "blobs/"+name)
		return "sha256:" + name
	}
	id := add(layer.Bytes())
	config := []byte(fmt.Sprintf(`{"os":"linux","architecture":"arm64","rootfs":{"type":"layers","diff_ids":[%q]}}`, id))
	add([]byte(fmt.Sprintf(`{
	"schemaVersion":2,
	"mediaType":"application/vnd.oci.image.manifest.v1+json",
	"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d},
	"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":%q,"size":%d}]
}`, add(config), len(config), id, layer.Len())))
	return entries
}
