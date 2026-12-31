//go:build linux || darwin

package guest

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPostgresRuntimeFiles(t *testing.T) {
	files := map[string]string{"usr/share/postgresql/17/postgres.bki": "catalog"}
	for name := range postgresRuntimeFiles() {
		files[name] = "inert"
	}
	blobs, pin, sum := postgresFixture(t, files)
	stage := func(t *testing.T) string {
		t.Helper()
		dir, err := stagePostgresBase(t.Context(), blobs, t.TempDir(), t.TempDir(), pin, sum)
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	const server = "usr/lib/postgresql/17/bin/postgres"
	const client = "usr/lib/postgresql/17/bin/psql"
	dir := stage(t)
	if err := preparePostgresRuntime(dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{client, "lib/aarch64-linux-gnu/libreadline.so.8", "lib/aarch64-linux-gnu/libtinfo.so.6"} {
		delete(files, name)
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatal("client file still present", name, err)
		}
	}
	for name := range files {
		want := os.FileMode(0444)
		switch name {
		case server, "usr/lib/postgresql/17/bin/initdb", "lib/ld-linux-aarch64.so.1", "bin/sh":
			want = 0555
		}
		if st, err := os.Lstat(filepath.Join(dir, name)); err != nil || st.Mode() != want {
			t.Fatal(name, st, err)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(dir string) error
	}{
		{"missing", func(dir string) error { return os.Remove(dir + "/lib/aarch64-linux-gnu/libc.so.6") }},
		{"extra", func(dir string) error { return os.WriteFile(dir+"/usr/lib/extra", nil, 0444) }},
		{"mode", func(dir string) error { return os.Chmod(dir+"/bin/sh", 0755) }},
		{"link", func(dir string) error { return os.Symlink(dir+"/bin", dir+"/lib/other") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := stage(t)
			if err := tc.change(dir); err != nil {
				t.Fatal(err)
			}
			if err := preparePostgresRuntime(dir); err == nil {
				t.Fatal("accepted unexpected runtime files")
			}
			for _, name := range []string{server, client} {
				if st, err := os.Lstat(filepath.Join(dir, name)); err != nil || st.Mode() != 0444 {
					t.Fatal("changed files before validation", name, st, err)
				}
			}
		})
	}
}
