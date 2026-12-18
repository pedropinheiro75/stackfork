//go:build linux || darwin

package recovery

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOfflineRestore(t *testing.T) {
	dir := privateDir(t)
	src := filepath.Join(dir, "source")
	backup := filepath.Join(dir, "backup")
	dst := filepath.Join(dir, "restored")
	data := bytes.Repeat([]byte("synthetic data"), 30000)
	if err := os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	pin, err := InspectDisk(t.Context(), src)
	if err != nil || pin.Size != int64(len(data)) || pin.SHA256 != sha256.Sum256(data) {
		t.Fatal("unexpected identity", err)
	}
	if err := CopyDisk(t.Context(), src, backup, pin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, []byte("new data"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- CopyDisk(t.Context(), backup, dst, pin) }()
	}
	a, b := <-done, <-done
	if !(a == nil && errors.Is(b, os.ErrExist) || b == nil && errors.Is(a, os.ErrExist)) {
		t.Fatal(a, b)
	}
	if got, err := InspectDisk(t.Context(), dst); err != nil || got != pin {
		t.Fatal("wrong restored data", err)
	}
	if err := os.WriteFile(dst, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := InspectDisk(t.Context(), backup); err != nil || got != pin {
		t.Fatal("modified backup", err)
	}
	if data, err := os.ReadFile(src); err != nil || string(data) != "new data" {
		t.Fatal("modified original", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 3 {
		t.Fatal("unexpected files", files, err)
	}
}

func TestRejectBadDisk(t *testing.T) {
	dir := privateDir(t)
	src := filepath.Join(dir, "image")
	dst := filepath.Join(dir, "restored")
	pin := Disk{Size: 4, SHA256: sha256.Sum256([]byte("data"))}
	for _, content := range []string{"", "da", "date", "data+"} {
		if err := os.WriteFile(src, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := CopyDisk(t.Context(), src, dst, pin); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
		if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
			t.Fatal("unexpected files", files, err)
		}
	}
	if err := os.WriteFile(src, []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := CopyDisk(t.Context(), src, dst, Disk{}); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted empty pin", err)
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := CopyDisk(t.Context(), src, dst, pin); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted shared destination directory", err)
	}
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := CopyDisk(ctx, src, dst, pin); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := os.Symlink(src, dst); err != nil {
		t.Fatal(err)
	}
	if err := CopyDisk(t.Context(), src, dst, pin); !errors.Is(err, os.ErrExist) {
		t.Fatal("replaced destination", err)
	}
	if err := CopyDisk(t.Context(), dst, filepath.Join(dir, "other"), pin); !errors.Is(err, ErrInvalid) {
		t.Fatal("followed symlink", err)
	}
	if err := os.Chmod(src, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectDisk(t.Context(), src); !errors.Is(err, ErrInvalid) {
		t.Fatal("accepted shared disk", err)
	}
}

// Run the interruption on a chunk boundary without relying on the
// scheduler or the speed of the filesystem.
type copyContext struct {
	context.Context
	afterWrite func()
}

func (c *copyContext) Err() error {
	if c.afterWrite != nil {
		c.afterWrite()
	}
	return c.Context.Err()
}

func TestInterruptedCopy(t *testing.T) {
	for _, change := range []string{"cancel", "grow", "truncate"} {
		t.Run(change, func(t *testing.T) {
			dir := privateDir(t)
			src := filepath.Join(dir, "source")
			dst := filepath.Join(dir, "backup")
			data := bytes.Repeat([]byte("data"), 128<<10)
			if err := os.WriteFile(src, data, 0600); err != nil {
				t.Fatal(err)
			}
			pin, err := InspectDisk(t.Context(), src)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := &copyContext{Context: ctx}
			interrupted := false
			c.afterWrite = func() {
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if entry.Name() == "source" {
						continue
					}
					info, err := entry.Info()
					if err != nil {
						t.Fatal(err)
					}
					if info.Size() == 0 || info.Size() >= pin.Size {
						continue
					}
					c.afterWrite = nil
					interrupted = true
					switch change {
					case "cancel":
						cancel()
					case "grow":
						err = os.Truncate(src, pin.Size+1)
					case "truncate":
						err = os.Truncate(src, info.Size())
					}
					if err != nil {
						t.Fatal(err)
					}
				}
			}
			err = CopyDisk(c, src, dst, pin)
			if !interrupted || err == nil || change == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("interrupted = %v, error = %v", interrupted, err)
			}
			files, err := os.ReadDir(dir)
			if err != nil || len(files) != 1 || files[0].Name() != "source" {
				t.Fatal("unexpected files", files, err)
			}
		})
	}
}
