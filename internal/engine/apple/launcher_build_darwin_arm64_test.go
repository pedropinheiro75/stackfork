//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The Swift launcher does not depend on boot inputs. Keep its signed bytes
// in this test process, never a path into another test's private directory.
var compiledLauncher = sync.OnceValues(func() (program []byte, err error) {
	dir, err := os.MkdirTemp("", "launcher-build-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	path := filepath.Join(dir, "launcher")
	for _, cmd := range []*exec.Cmd{
		exec.CommandContext(ctx, "/usr/bin/swiftc", "-swift-version", "5", "testdata/launch.swift", "-o", path),
		exec.CommandContext(ctx, "/usr/bin/codesign", "--sign", "-", "--entitlements", "testdata/entitlement.plist", path),
	} {
		if out, err := cmd.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("%s: %w\n%s", cmd.Path, err, out)
		}
	}
	return os.ReadFile(path)
})

func writeTestLauncher(path string) error {
	program, err := compiledLauncher()
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		return err
	}
	_, err = f.Write(program)
	return errors.Join(err, f.Close())
}

func TestPrivateLaunchers(t *testing.T) {
	write := func() (string, []byte) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "launcher")
		if err := writeTestLauncher(path); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.CommandContext(t.Context(), "/usr/bin/codesign", "--verify", "--strict", path).CombinedOutput(); err != nil {
			t.Fatalf("verify launcher: %v\n%s", err, out)
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode() != 0700 {
			t.Fatal("expected a private executable", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return path, data
	}
	first, signed := write()
	second, other := write()
	if !bytes.Equal(signed, other) {
		t.Fatal("different signed launchers")
	}
	if err := os.WriteFile(first, []byte("changed"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeTestLauncher(first); !errors.Is(err, os.ErrExist) {
		t.Fatal("expected a collision", err)
	}
	if data, err := os.ReadFile(second); err != nil || !bytes.Equal(data, signed) {
		t.Fatal("another boot changed the launcher", err)
	}
	_, later := write()
	if !bytes.Equal(later, signed) {
		t.Fatal("a changed launcher reached a later boot")
	}
}
