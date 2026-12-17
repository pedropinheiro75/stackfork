package image

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
)

func inspectedFixture(t *testing.T) (cache, pin, compressed string) {
	t.Helper()
	src, pin, compressed := fixture(t, nil)
	cache = t.TempDir()
	if err := Import(t.Context(), cache, src, pin); err != nil {
		t.Fatal(err)
	}
	return cache, pin, compressed
}

func assertClean(t *testing.T, dir string) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatalf("leftover inspection files: %v %v", files, err)
	}
}

func TestInspectLayer(t *testing.T) {
	cache, pin, _ := inspectedFixture(t)
	parent := t.TempDir()
	for _, i := range []int{0, 1, 2} {
		called := 0
		err := InspectLayer(t.Context(), cache, pin, i, parent, func(path string) error {
			called++
			if filepath.Dir(path) != parent {
				t.Fatal("unexpected scratch path")
			}
			data, err := os.ReadFile(filepath.Join(path, "hello"))
			if string(data) != "ok" || err != nil {
				t.Fatal("missing content", err)
			}
			return nil
		})
		if err != nil || called != 1 {
			t.Fatalf("layer %d: %d visits, %v", i, called, err)
		}
		assertClean(t, parent)
	}
}

func TestInspectLayerRejections(t *testing.T) {
	cache, pin, compressed := inspectedFixture(t)
	parent := t.TempDir()
	reject := func(pin string, i int) {
		t.Helper()
		err := InspectLayer(t.Context(), cache, pin, i, parent, func(string) error { t.Fatal("visited rejected image"); return nil })
		if err == nil {
			t.Fatal("accepted invalid layer")
		}
		assertClean(t, parent)
	}
	reject("../invalid", 0)
	reject(pin, -1)
	reject(pin, 3)
	reject(digest(nil), 0)
	if InspectLayer(t.Context(), cache, pin, 0, parent, nil) == nil {
		t.Fatal("nil visitor")
	}
	// Even a request for the first layer requires a valid last layer.
	path := filepath.Join(cache, pin[7:], compressed)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	reject(pin, 0)
}

func TestInspectUnsupportedLayer(t *testing.T) {
	raw := []byte("valid digest but not a tar file")
	sum := digest(raw)
	src, pin, _ := fixture(t, func(m *manifest, c *config) {
		m.Layers[1] = descriptor{MediaType: tarType, Digest: sum, Size: int64(len(raw))}
		c.Root.IDs[1] = sum
	})
	src[sum[7:]] = &fstest.MapFile{Data: raw}
	cache, parent := t.TempDir(), t.TempDir()
	if err := Import(t.Context(), cache, src, pin); err != nil {
		t.Fatal(err)
	}
	if err := InspectLayer(t.Context(), cache, pin, 1, parent, func(string) error { t.Fatal("visited invalid archive"); return nil }); err == nil {
		t.Fatal("accepted invalid archive")
	}
	assertClean(t, parent)
}

func TestInspectionLifetime(t *testing.T) {
	cache, pin, _ := inspectedFixture(t)
	parent := t.TempDir()
	stopped := errors.New("stop")
	err := InspectLayer(t.Context(), cache, pin, 0, parent, func(string) error { return stopped })
	if !errors.Is(err, stopped) {
		t.Fatal(err)
	}
	assertClean(t, parent)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err = InspectLayer(ctx, cache, pin, 1, parent, func(string) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	assertClean(t, parent)
	func() {
		defer func() {
			if recover() != stopped {
				t.Fatal("lost visitor panic")
			}
		}()
		_ = InspectLayer(t.Context(), cache, pin, 2, parent, func(string) error { panic(stopped) })
	}()
	assertClean(t, parent)
}

func TestInspectRedirectedImage(t *testing.T) {
	cache, pin, _ := inspectedFixture(t)
	dir := filepath.Join(cache, pin[7:])
	if err := os.Rename(dir, dir+".real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+".real", dir); err != nil {
		t.Skip(err)
	}
	err := InspectLayer(t.Context(), cache, pin, 0, t.TempDir(), func(string) error { t.Fatal("visited redirected image"); return nil })
	if err == nil {
		t.Fatal("followed a redirected image directory")
	}
}
