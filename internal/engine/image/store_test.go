package image

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

func digest(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }

func fixture(t *testing.T, edit func(*manifest, *config)) (fstest.MapFS, string, string) {
	t.Helper()
	src := fstest.MapFS{}
	blob := func(kind string, data []byte) descriptor {
		sum := digest(data)
		src[sum[7:]] = &fstest.MapFile{Data: data}
		return descriptor{MediaType: kind, Digest: sum, Size: int64(len(data))}
	}
	var raw, zipped bytes.Buffer
	w := tar.NewWriter(&raw)
	if err := w.WriteHeader(&tar.Header{Name: "hello", Size: 2, Mode: 0600}); err != nil {
		t.Fatal(err)
	}
	w.Write([]byte("ok"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	z := gzip.NewWriter(&zipped)
	z.Write(raw.Bytes())
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	a, b := blob(tarType, raw.Bytes()), blob(gzipType, zipped.Bytes())
	m := manifest{Version: 2, MediaType: manifestType, Layers: []descriptor{a, b, b}}
	c := config{OS: "linux", Arch: "arm64"}
	c.Root.Type = "layers"
	sum := digest(raw.Bytes())
	c.Root.IDs = []string{sum, sum, sum}
	if edit != nil {
		edit(&m, &c)
	}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	m.Config = blob(configType, data)
	data, err = json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return src, blob(manifestType, data).Digest, b.Digest[7:]
}

func TestConcurrentImport(t *testing.T) {
	src, pin, layer := fixture(t, nil)
	root := t.TempDir()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := Import(t.Context(), root, src, pin); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	dir := filepath.Join(root, pin[7:])
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 4 {
		t.Fatalf("unexpected cache contents: %v %v", files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil || digest(b)[7:] != f.Name() {
			t.Fatal("bad cached bytes", err)
		}
	}
	path := filepath.Join(dir, layer)
	if err := os.WriteFile(path, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Import(t.Context(), root, src, pin); err == nil {
		t.Fatal("reused corrupt entry")
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "corrupt" {
		t.Fatal("overwrote existing entry")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 {
		t.Fatal("staging leaked")
	}
}

func TestRejection(t *testing.T) {
	for name, edit := range map[string]func(*manifest, *config){
		"schema":    func(m *manifest, _ *config) { m.Version = 1 },
		"os":        func(_ *manifest, c *config) { c.OS = "windows" },
		"arch":      func(_ *manifest, c *config) { c.Arch = "amd64" },
		"root":      func(_ *manifest, c *config) { c.Root.Type = "other" },
		"diffID":    func(_ *manifest, c *config) { c.Root.IDs[1] = digest(nil) },
		"count":     func(_ *manifest, c *config) { c.Root.IDs = nil },
		"size":      func(m *manifest, _ *config) { m.Layers[0].Size++ },
		"path":      func(m *manifest, _ *config) { m.Layers[0].Digest = "sha256:../x" },
		"type":      func(m *manifest, _ *config) { m.Layers[0].MediaType = "other" },
		"gzip":      func(m *manifest, _ *config) { m.Layers[0].MediaType = gzipType },
		"duplicate": func(m *manifest, _ *config) { m.Layers[2].Size++ },
	} {
		t.Run(name, func(t *testing.T) {
			src, pin, _ := fixture(t, edit)
			reject(t, src, pin, defaults)
		})
	}
	src, pin, key := fixture(t, nil)
	reject(t, src, "sha256:../../escape", defaults)
	limits := defaults
	limits.expanded = 2047
	reject(t, src, pin, limits)
	limits = defaults
	limits.stored = 2048
	reject(t, src, pin, limits)
	src[key].Data[10] ^= 1
	reject(t, src, pin, defaults)
	delete(src, key)
	reject(t, src, pin, defaults)
}

func reject(t *testing.T, src fstest.MapFS, pin string, b limits) {
	t.Helper()
	root := t.TempDir()
	if err := store(t.Context(), root, src, pin, b); err == nil {
		t.Fatal("accepted invalid input")
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 0 {
		t.Fatal("partial import", err)
	}
}

func TestInvalidMetadata(t *testing.T) {
	for _, extra := range []string{`"schemaVersion":1,`, `"SCHEMAVERSION":1,`, `"artifactType":"other",`, `"subject":{},`} {
		src, pin, _ := fixture(t, nil)
		b := []byte("{" + extra + string(src[pin[7:]].Data[1:]))
		pin = digest(b)
		src[pin[7:]] = &fstest.MapFile{Data: b}
		reject(t, src, pin, defaults)
	}
}

func TestCancellation(t *testing.T) {
	src, pin, _ := fixture(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Import(ctx, t.TempDir(), src, pin); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestNoSymlink(t *testing.T) {
	src, pin, _ := fixture(t, nil)
	root := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(root, strings.TrimPrefix(pin, "sha256:"))); err != nil {
		t.Skip(err)
	}
	if err := Import(t.Context(), root, src, pin); err == nil {
		t.Fatal("followed symlink")
	}
}

type cancelSource struct {
	fstest.MapFS
	onOpen string
	cancel context.CancelFunc
}

func (s cancelSource) Open(name string) (fs.File, error) {
	if name == s.onOpen {
		s.cancel()
	}
	return s.MapFS.Open(name)
}

func TestInterruptedImport(t *testing.T) {
	src, pin, key := fixture(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	root := t.TempDir()
	if err := Import(ctx, root, cancelSource{src, key, cancel}, pin); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Fatal("partial import")
	}
	if err := Import(t.Context(), root, src, pin); err != nil {
		t.Fatal(err)
	}
}

func TestCompressedLimitAndTruncation(t *testing.T) {
	src, pin, key := fixture(t, nil)
	b := defaults
	b.expanded = 4095
	reject(t, src, pin, b)
	b.expanded = 6143
	reject(t, src, pin, b)
	// Pin a damaged gzip stream so its stored hash is valid.
	var m manifest
	if err := json.Unmarshal(src[pin[7:]].Data, &m); err != nil {
		t.Fatal(err)
	}
	data := src[key].Data
	data = data[:len(data)-2]
	sum := digest(data)
	src[sum[7:]] = &fstest.MapFile{Data: data}
	m.Layers[1].Size = int64(len(data))
	m.Layers[1].Digest = sum
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	src[digest(raw)[7:]] = &fstest.MapFile{Data: raw}
	reject(t, src, digest(raw), defaults)
}

func TestDescriptorSources(t *testing.T) {
	src, pin, _ := fixture(t, nil)
	for _, extra := range []string{`"urls":["https://invalid.example"],`, `"data":"AA==",`} {
		b := bytes.Replace(src[pin[7:]].Data, []byte(`"config":{`), []byte(`"config":{`+extra), 1)
		src[digest(b)[7:]] = &fstest.MapFile{Data: b}
		reject(t, src, digest(b), defaults)
	}
}

func TestAmbiguousNames(t *testing.T) {
	for _, input := range []string{
		`{"architecture":"amd64","archİtecture":"arm64"}`,
		`{"layers":[{"digest":"first","d\u0130gest":"second"}]}`,
		`{"config":{"key":"first","\u212aey":"second"}}`,
		`{"size":1,"\u0073ize":2}`,
	} {
		if uniqueKeys([]byte(input)) {
			t.Fatal("accepted ambiguous member name")
		}
	}
	if !uniqueKeys([]byte(`{"description":"İstanbul"}`)) {
		t.Fatal("refused Unicode value")
	}
}

func TestMetadataBounds(t *testing.T) {
	src, pin, _ := fixture(t, nil)
	raw := src[pin[7:]].Data
	raw = append(raw, bytes.Repeat([]byte(" "), maxJSON-len(raw)+1)...)
	src[digest(raw)[7:]] = &fstest.MapFile{Data: raw}
	reject(t, src, digest(raw), defaults)
	for _, edit := range []func(*manifest, *config){
		func(m *manifest, c *config) {
			for len(m.Layers) < 65 {
				m.Layers = append(m.Layers, m.Layers[0])
				c.Root.IDs = append(c.Root.IDs, c.Root.IDs[0])
			}
		},
		func(m *manifest, _ *config) { m.MediaType = configType },
		func(_ *manifest, c *config) { c.Variant = "v9" },
	} {
		src, pin, _ := fixture(t, edit)
		reject(t, src, pin, defaults)
	}
}
