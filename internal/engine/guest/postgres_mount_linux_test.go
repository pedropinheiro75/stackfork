package guest

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/fstest"
)

func TestPostgresMountAdmission(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	path, release, err := OpenPostgresBase(ctx, fstest.MapFS{})
	if !errors.Is(err, context.Canceled) || path != "" || release != nil {
		t.Fatalf("canceled open returned %q, %v", path, err)
	}
	if os.Getpid() != 1 {
		path, release, err = OpenPostgresBase(t.Context(), fstest.MapFS{})
		if !errors.Is(err, syscall.EPERM) || path != "" || release != nil {
			t.Fatalf("open outside guest init returned %q, %v", path, err)
		}
	}
}

func TestPostgresMountOwnership(t *testing.T) {
	path := filepath.Join(t.TempDir(), "base")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	var other postgresMount
	if err := other.open(path, "size=1m"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("existing directory accepted: %v", err)
	}
	if err := other.close(); err != nil {
		t.Fatal(err)
	}
	// Simulate a failed mount with an unexpected entry under its mount point.
	// Cleanup must leave it alone and retain the path for a retry.
	entry := filepath.Join(path, "keep")
	if err := os.WriteFile(entry, nil, 0600); err != nil {
		t.Fatal(err)
	}
	owner := postgresMount{path: path}
	if err := owner.close(); !errors.Is(err, syscall.ENOTEMPTY) {
		t.Fatalf("expected nonempty directory error, got %v", err)
	}
	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	if err := owner.close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := owner.close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal("second close removed the next owner's directory", err)
	}
}
