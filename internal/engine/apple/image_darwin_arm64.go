//go:build enginevm

package apple

import (
	"archive/tar"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
)

type appFile struct {
	name string
	body []byte
}

// The guest verifies both manifests independently. Keep the original
// manifest bytes, including whitespace, for each pinned image.
func writeImage(private, folder string, files []appFile, entry string) ([]string, string, error) {
	var layer bytes.Buffer
	w := tar.NewWriter(&layer)
	for _, f := range files {
		if err := w.WriteHeader(&tar.Header{Name: f.name, Typeflag: tar.TypeReg, Mode: 0600, Size: int64(len(f.body)), Format: tar.FormatUSTAR}); err != nil {
			return nil, "", err
		}
		if _, err := w.Write(f.body); err != nil {
			return nil, "", err
		}
	}
	if err := w.Close(); err != nil {
		return nil, "", err
	}
	dir := filepath.Join(private, folder)
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, "", err
	}
	entries := []string{folder}
	var failure error
	add := func(data []byte) string {
		name := digest(data)
		if failure == nil {
			failure = os.WriteFile(filepath.Join(dir, name), data, 0600)
		}
		entries = append(entries, folder+"/"+name)
		return "sha256:" + name
	}
	id := add(layer.Bytes())
	if folder == "blobs" {
		config := []byte(fmt.Sprintf(`{"os":"linux","architecture":"arm64","rootfs":{"type":"layers","diff_ids":[%q]}}`, id))
		pin := add([]byte(fmt.Sprintf(`{
	"schemaVersion":2,
	"mediaType":"application/vnd.oci.image.manifest.v1+json",
	"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d},
	"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":%q,"size":%d}]
}`, add(config), len(config), id, layer.Len())))
		return entries, pin, failure
	}
	config := []byte(fmt.Sprintf(`{"os":"linux","architecture":"arm64","config":{"User":"1001:1001","Entrypoint":[%q],"Env":["GOMAXPROCS=1"]},"rootfs":{"type":"layers","diff_ids":[%q]}}`, entry, id))
	pin := add([]byte(fmt.Sprintf(`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json",
"config":{"mediaType":"application/vnd.oci.image.config.v1+json","digest":%q,"size":%d},
"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","digest":%q,"size":%d}]}`, add(config), len(config), id, layer.Len())))
	return entries, pin, failure
}

func writeSample(private string) ([]string, error) {
	entries, _, err := writeImage(private, "blobs", []appFile{{"sample", []byte("from the verified layer")}}, "")
	return entries, err
}
