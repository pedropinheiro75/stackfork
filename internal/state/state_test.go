package state

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestDirPermissions(t *testing.T) {
	base := t.TempDir()
	dir, err := Dir(base, "sf-app-abc")
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700, got %o", fi.Mode().Perm())
	}
}

func TestWritePrivatePermissionsAndAtomicity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "manifest.json")
	if err := WritePrivate(path, map[string]string{"a": "b"}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600, got %o", fi.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected only the final file, no leftover temp files, got %v", entries)
	}

	// Overwriting must replace the content, not append.
	if err := WritePrivate(path, map[string]string{"c": "d"}); err != nil {
		t.Fatal(err)
	}
	m, err := ReadManifestRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, has := m["a"]; has {
		t.Fatalf("expected old content replaced, got %v", m)
	}
	if m["c"] != "d" {
		t.Fatalf("expected new content, got %v", m)
	}
}

func TestReadManifestMissingReturnsNil(t *testing.T) {
	m, err := ReadManifest(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatal(err)
	}
	if m != nil {
		t.Fatalf("expected nil for a missing manifest, got %+v", m)
	}
}

// eachBase runs test on state directories whose names a pattern would read in another way,
// and on a plain one. neighbour is state1, beside it, which most of those patterns match.
func eachBase(t *testing.T, test func(t *testing.T, base, neighbour string)) {
	t.Helper()
	names := []string{"state", "state[1]", "state["}
	if runtime.GOOS != "windows" { // these cannot be in a file name there
		names = append(names, "state*", "state?", `state\[1]`)
	}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			base, neighbour := filepath.Join(parent, name), filepath.Join(parent, "state1")
			for _, dir := range []string{base, neighbour} {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			test(t, base, neighbour)
		})
	}
}

func writeManifestAt(t *testing.T, base string, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		dir := filepath.Join(base, d)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := WritePrivate(filepath.Join(dir, "manifest.json"), &Manifest{Project: d}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestManifestsReadTheStateDirectoryLiterally(t *testing.T) {
	eachBase(t, func(t *testing.T, base, neighbour string) {
		writeManifestAt(t, base, "sf-a", "sf-a-b", "idv-old", "other", filepath.Join("sf-a", "sf-deep"))
		writeManifestAt(t, neighbour, "sf-a", "sf-decoy", "idv-decoy", "decoy")
		if err := os.Mkdir(filepath.Join(base, "sf-empty"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "sf-file"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		at := func(dirs ...string) (paths []string) {
			for _, d := range dirs {
				paths = append(paths, filepath.Join(base, d, "manifest.json"))
			}
			return paths
		}
		for prefix, want := range map[string][]string{
			"sf":   at("sf-a-b", "sf-a"), // the order of the whole paths: - is before the separator
			"idv":  at("idv-old"),
			"none": nil,
		} {
			if got, err := Manifests(base, prefix); err != nil || !slices.Equal(got, want) {
				t.Errorf("%s: got %q, %v, want %q", prefix, got, err, want)
			}
		}
		if got, want := AllManifests(base), at("idv-old", "other", "sf-a", "sf-a-b"); !slices.Equal(got, want) {
			t.Errorf("all: got %q, want %q", got, want)
		}
	})
}

func TestManifestsOfAMissingStateDirectory(t *testing.T) {
	eachBase(t, func(t *testing.T, base, neighbour string) {
		writeManifestAt(t, neighbour, "sf-decoy")
		if err := os.Remove(base); err != nil {
			t.Fatal(err)
		}
		if got, err := Manifests(base, "sf"); err != nil || len(got) != 0 {
			t.Errorf("got %q, %v", got, err)
		}
		if got := AllManifests(base); len(got) != 0 {
			t.Errorf("all: got %q", got)
		}
		if ClaimedHostname(base, "sf", "sf-a", "x.localhost") {
			t.Error("nobody claims there")
		}
	})
}

func TestSHA256File(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	sum, err := SHA256File(path)
	if err != nil {
		t.Fatal(err)
	}
	const want = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if sum != want {
		t.Fatalf("got %s want %s", sum, want)
	}
}

func TestLockExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".lock")
	l1, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l1.Release()

	done := make(chan struct{})
	go func() {
		l2, err := AcquireLock(path)
		if err != nil {
			t.Error(err)
			close(done)
			return
		}
		l2.Release()
		close(done)
	}()

	select {
	case <-done:
		t.Fatal("second lock acquired while the first was still held")
	default:
	}
	l1.Release()
	<-done
}

func TestForgetSecretDropsManifestAndKeptReferences(t *testing.T) {
	dir := t.TempDir()
	if err := WritePrivate(filepath.Join(dir, "manifest.json"), &Manifest{Secrets: map[string]string{"A": "env:A", "B": "env:B"}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := ForgetSecret(dir, "A"); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	if got := RecordedSecrets(dir); len(got) != 1 || got["B"] == "" {
		t.Errorf("manifest: %v", got)
	}
	os.Remove(filepath.Join(dir, "manifest.json"))
	WritePrivate(filepath.Join(dir, KeptSecrets), map[string]string{"B": "env:B"})
	if ok, _ := ForgetSecret(dir, "B"); !ok {
		t.Error("kept B not found")
	}
	if got := RecordedSecrets(dir); len(got) != 0 {
		t.Errorf("kept: %v", got)
	}
	if ok, _ := ForgetSecret(dir, "B"); ok {
		t.Error("nothing left to forget")
	}
}
