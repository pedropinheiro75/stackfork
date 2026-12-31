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
	const initializer = "usr/lib/postgresql/17/bin/initdb"
	const loader = "lib/ld-linux-aarch64.so.1"
	const readline = "lib/aarch64-linux-gnu/libreadline.so.8"
	const tinfo = "lib/aarch64-linux-gnu/libtinfo.so.6"
	for _, name := range []string{server, client, initializer, loader, "bin/sh", readline, tinfo} {
		if _, ok := files[name]; !ok {
			t.Fatal("missing profile input", name)
		}
	}
	for _, tc := range []struct {
		name    string
		profile postgresFileProfile
		modes   map[string]os.FileMode
	}{
		{"session", postgresSessionFiles, map[string]os.FileMode{
			server: 0555, client: 0555, loader: 0555, initializer: 0, "bin/sh": 0,
		}},
		{"setup", postgresSetupFiles, map[string]os.FileMode{
			server: 0555, initializer: 0555, loader: 0555, "bin/sh": 0555, client: 0, readline: 0, tinfo: 0,
		}},
		{"reader", postgresDataOnly, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := stage(t)
			if err := preparePostgresRuntime(dir, tc.profile); err != nil {
				t.Fatal(err)
			}
			for name := range files {
				want, ok := tc.modes[name]
				if !ok {
					want = 0444
				}
				st, err := os.Lstat(filepath.Join(dir, name))
				if want == 0 && os.IsNotExist(err) {
					continue
				}
				if err != nil || want == 0 || st.Mode() != want {
					t.Fatalf("%s: want %o, got %v, %v", name, want, st, err)
				}
			}
			if tc.profile != postgresDataOnly {
				for _, next := range []postgresFileProfile{postgresSetupFiles, postgresSessionFiles} {
					if preparePostgresRuntime(dir, next) == nil {
						t.Fatal("reused a prepared tree")
					}
				}
			}
		})
	}
	for _, profile := range []postgresFileProfile{0, 255} {
		dir := stage(t)
		if preparePostgresRuntime(dir, profile) == nil {
			t.Fatal("accepted unknown profile", profile)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(dir string) error
	}{
		{"missing", func(dir string) error { return os.Remove(dir + "/lib/aarch64-linux-gnu/libc.so.6") }},
		{"missing setup tool", func(dir string) error { return os.Remove(dir + "/" + initializer) }},
		{"missing client library", func(dir string) error { return os.Remove(dir + "/" + readline) }},
		{"extra", func(dir string) error { return os.WriteFile(dir+"/usr/lib/extra", nil, 0444) }},
		{"mode", func(dir string) error { return os.Chmod(dir+"/bin/sh", 0755) }},
		{"link", func(dir string) error { return os.Symlink(dir+"/bin", dir+"/lib/other") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := stage(t)
			if err := tc.change(dir); err != nil {
				t.Fatal(err)
			}
			for _, profile := range []postgresFileProfile{postgresSetupFiles, postgresSessionFiles} {
				if err := preparePostgresRuntime(dir, profile); err == nil {
					t.Fatal("accepted unexpected runtime files", profile)
				}
				for _, name := range []string{server, client, tinfo} {
					if st, err := os.Lstat(filepath.Join(dir, name)); err != nil || st.Mode() != 0444 {
						t.Fatal("changed files before validation", name, st, err)
					}
				}
			}
		})
	}
}
