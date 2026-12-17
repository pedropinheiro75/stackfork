package layer

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func file(name string) tar.Header {
	return tar.Header{Format: tar.FormatUSTAR, Name: name, Mode: 0755, Typeflag: tar.TypeReg, Size: 3}
}

func archive(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range entries {
		if err := w.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := w.Write([]byte("abc")); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestStage(t *testing.T) {
	parent := t.TempDir()
	data := archive(t, file("app/one"), tar.Header{Format: tar.FormatUSTAR, Name: "app/", Typeflag: tar.TypeDir}, file("app/two"))
	var prev string
	for range 2 {
		dir, err := Stage(t.Context(), parent, bytes.NewReader(data), sha256.Sum256(data))
		if err != nil {
			t.Fatal(err)
		}
		if dir == prev || filepath.Dir(dir) != parent {
			t.Fatal("shared directory")
		}
		prev = dir
		for _, name := range []string{"one", "two"} {
			p := filepath.Join(dir, "app", name)
			if b, err := os.ReadFile(p); err != nil || string(b) != "abc" {
				t.Fatal("wrong contents", err)
			}
			s, err := os.Stat(p)
			if err != nil || s.Mode().Perm()&0111 != 0 {
				t.Fatal("restored execute bit", err)
			}
		}
	}
}

func refused(t *testing.T, r io.Reader, sum [32]byte, b budget) {
	t.Helper()
	parent := t.TempDir()
	target := filepath.Join(parent, "other")
	if err := os.WriteFile(target, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if dir, err := stage(t.Context(), parent, r, sum, b); err == nil || dir != "" {
		t.Fatalf("returned %q %v", dir, err)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 1 {
		t.Fatal("left a partial tree", err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "keep" {
		t.Fatal("changed existing data")
	}
}

func TestRejectEntries(t *testing.T) {
	for _, name := range []string{"../other", "/absolute", "a//b", "a/./b", "a/../b", "a\\b", "c:device", "a/.wh.b", "a/.wh..wh..opq/next", "a/../other", "a."} {
		t.Run(name, func(t *testing.T) {
			data := archive(t, file("ok"), file(name))
			refused(t, bytes.NewReader(data), sha256.Sum256(data), maximum)
		})
	}
	for _, kind := range []byte{tar.TypeSymlink, tar.TypeLink, tar.TypeFifo, tar.TypeBlock, tar.TypeChar} {
		h := tar.Header{Name: "item", Typeflag: kind, Format: tar.FormatUSTAR}
		if kind == tar.TypeLink || kind == tar.TypeSymlink {
			h.Linkname = "../other"
		}
		data := archive(t, file("ok"), h)
		refused(t, bytes.NewReader(data), sha256.Sum256(data), maximum)
	}
	privileged := file("setuid")
	privileged.Mode = 04755
	pax := file("extended")
	pax.Format = tar.FormatPAX
	pax.PAXRecords = map[string]string{"VENDOR.key": "value"}
	for _, h := range []tar.Header{privileged, pax, file("ok"), file("ok/item")} {
		data := archive(t, file("ok"), h)
		refused(t, bytes.NewReader(data), sha256.Sum256(data), maximum)
	}
}

func TestIntegrity(t *testing.T) {
	data := archive(t, file("a/b/c"))
	refused(t, bytes.NewReader(data), sha256.Sum256([]byte("wrong")), maximum)
	for _, bad := range [][]byte{data[:513], data[:len(data)-512], data[:len(data)-1024], append(bytes.Clone(data), 1), append(bytes.Clone(data), data...)} {
		refused(t, bytes.NewReader(bad), sha256.Sum256(bad), maximum)
	}
	for _, reduce := range []func(*budget){
		func(b *budget) { b.bytes = int64(len(data) - 1) },
		func(b *budget) { b.file = 2 },
		func(b *budget) { b.entries = 0 },
		func(b *budget) { b.nodes = 2 },
		func(b *budget) { b.depth = 2 },
	} {
		b := maximum
		reduce(&b)
		refused(t, bytes.NewReader(data), sha256.Sum256(data), b)
	}
}

type cancelReader struct {
	io.Reader
	cancel context.CancelFunc
}

func (r cancelReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.cancel()
	return n, err
}

func TestCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	data := archive(t, file("x"))
	parent := t.TempDir()
	_, err := Stage(ctx, parent, cancelReader{bytes.NewReader(data), cancel}, sha256.Sum256(data))
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
		t.Fatal("stage survived cancellation")
	}
}

func TestRejectRedirectedParent(t *testing.T) {
	parent := t.TempDir()
	link := filepath.Join(parent, "link")
	if err := os.Symlink(parent, link); err != nil {
		t.Skip(err)
	}
	data := archive(t, file("ok"))
	for _, name := range []string{"", link} {
		if _, err := Stage(t.Context(), name, bytes.NewReader(data), sha256.Sum256(data)); err == nil {
			t.Fatal("invalid parent")
		}
	}
}

func TestInterruptedSource(t *testing.T) {
	data := archive(t, file("first"), file("second"))
	r := io.MultiReader(bytes.NewReader(data[:1537]), errReader{})
	refused(t, r, sha256.Sum256(data), maximum)
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("interrupted read") }
