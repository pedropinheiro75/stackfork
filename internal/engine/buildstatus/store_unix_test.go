//go:build darwin || linux

package buildstatus

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func newStore(t *testing.T) Store {
	t.Helper()
	dir := t.TempDir()
	// Newly created files can inherit their group from the parent.
	f, err := os.CreateTemp(dir, "owner")
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.Name()); err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return Store{dir, st.Uid, st.Gid}
}

func fileInfo(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestCreateOnce(t *testing.T) {
	s := newStore(t)
	value := filepath.Join(s.Dir, "value")
	if err := s.Create(Record{}); err == nil {
		t.Fatal("saved invalid record")
	}
	if err := s.Create(examples[0].record); err != nil {
		t.Fatal(err)
	}
	before := fileInfo(t, value)
	if before.Mode() != 0600 || before.Size() != 32 {
		t.Fatal(before)
	}
	if err := s.Create(examples[1].record); err == nil {
		t.Fatal("overwrote first record")
	}
	for _, read := range []func() (Record, error){s.Open, s.Open, s.Recover} {
		got, err := read()
		if err != nil || got != examples[0].record {
			t.Fatalf("read %+v: %v", got, err)
		}
		after := fileInfo(t, value)
		if !os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
			t.Fatal("read changed the committed file")
		}
	}
	if _, err := os.Lstat(filepath.Join(s.Dir, "pending")); !os.IsNotExist(err) {
		t.Fatal("left pending")
	}
}

func TestRecovery(t *testing.T) {
	for _, data := range []string{"", "0101", examples[1].wire} {
		s := newStore(t)
		stage := filepath.Join(s.Dir, "pending")
		if err := os.WriteFile(stage, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Recover(); err == nil {
			t.Fatal("promoted pending")
		}
		if err := s.Create(examples[0].record); err == nil {
			t.Fatal("reused pending")
		}
		if b, err := os.ReadFile(stage); err != nil || string(b) != data {
			t.Fatal("changed orphan")
		}
		value := filepath.Join(s.Dir, "value")
		if err := os.WriteFile(value, []byte(examples[0].wire), 0600); err != nil {
			t.Fatal(err)
		}
		if r, err := s.Open(); err != nil || r != examples[0].record {
			t.Fatal("read pending")
		}
		fileInfo(t, stage)
		if r, err := s.Recover(); err != nil || r != examples[0].record {
			t.Fatalf("recovery: %+v %v", r, err)
		}
		if _, err := os.Lstat(stage); !os.IsNotExist(err) {
			t.Fatal("kept pending")
		}
	}
}

func TestUnsafeFiles(t *testing.T) {
	for _, name := range []string{"value", "pending"} {
		kinds := []string{"link", "fifo", "directory", "hardlink", "mode", "oversize"}
		// A wrong expected owner would reject value before checking pending.
		if name == "value" {
			kinds = append(kinds, "user", "group")
		}
		for _, kind := range kinds {
			t.Run(name+"/"+kind, func(t *testing.T) {
				s := newStore(t)
				path := filepath.Join(s.Dir, name)
				if name == "pending" {
					if err := s.Create(examples[0].record); err != nil {
						t.Fatal(err)
					}
				}
				data := []byte(examples[0].wire)
				other := filepath.Join(s.Dir, "other")
				if err := os.WriteFile(other, data, 0600); err != nil {
					t.Fatal(err)
				}
				var err error
				switch kind {
				case "link":
					err = os.Symlink(other, path)
				case "fifo":
					err = syscall.Mkfifo(path, 0600)
				case "directory":
					err = os.Mkdir(path, 0700)
				case "hardlink":
					err = os.Link(other, path)
				default:
					if kind == "oversize" {
						data = append(data, 'a')
					}
					if err := os.WriteFile(path, data, 0600); err != nil {
						t.Fatal(err)
					}
					switch kind {
					case "mode":
						err = os.Chmod(path, 0644)
					case "user":
						s.UID++
					case "group":
						s.GID++
					}
				}
				if err != nil {
					t.Fatal(err)
				}
				before := fileInfo(t, path)
				if err := s.Create(examples[1].record); err == nil {
					t.Fatal("replaced unsafe file")
				}
				if _, err := s.Recover(); err == nil {
					t.Fatal("accepted unsafe file")
				}
				if !os.SameFile(before, fileInfo(t, path)) {
					t.Fatal("changed unsafe file")
				}
			})
		}
	}
}

func TestInvalidSavedRecord(t *testing.T) {
	for _, data := range []string{"", examples[0].wire[:31], "ff" + examples[0].wire[2:]} {
		s := newStore(t)
		if err := os.WriteFile(filepath.Join(s.Dir, "value"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		stage := filepath.Join(s.Dir, "pending")
		if err := os.WriteFile(stage, []byte(examples[0].wire), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Recover(); err == nil {
			t.Fatal("ignored invalid saved record")
		}
		fileInfo(t, stage)
	}
}

func TestStoreDirectory(t *testing.T) {
	t.Chdir(t.TempDir())
	s := newStore(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(s.Dir, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"", ".", link, s.Dir + "/."} {
		bad := s
		bad.Dir = dir
		if err := bad.Create(examples[0].record); err == nil {
			t.Fatal("wrote outside a clean absolute directory")
		}
	}
	if err := s.Create(examples[0].record); err != nil {
		t.Fatal(err)
	}
	s.Dir = link
	if _, err := s.Open(); err == nil {
		t.Fatal("read through directory symlink")
	}
}
