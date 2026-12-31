//go:build linux || darwin

package guest

import (
	"crypto/sha256"
	"os"
	"strings"
	"testing"
)

func TestPostgresInitResult(t *testing.T) {
	const boot = "running bootstrap script ... ok\n"
	const catalog = "performing post-bootstrap initialization ... ok\n"
	const sync = "syncing data to disk ... ok\n"
	const stdout = "creating configuration files ... ok\n" + boot + catalog + sync
	const shell = "sh: 1: locale: not found\n"
	const warning = "2026-12-31 16:00:00.000 UTC [7] WARNING:  no usable system locales were found\n"
	const pair = shell + warning
	for _, stderr := range []string{"", pair} {
		if err := CheckPostgresInit(JobResult{Stdout: []byte(stdout), Stderr: []byte(stderr)}); err != nil {
			t.Fatalf("rejected successful status with stderr %q: %v", stderr, err)
		}
	}
	for _, out := range []string{
		"", boot + sync, catalog + boot + sync, catalog + sync, boot + catalog,
		"partial " + boot + catalog + sync, stdout + "failed\n", strings.TrimSuffix(stdout, "\n"),
		stdout + boot + catalog + sync, strings.Repeat("x", OutputLimit) + stdout,
	} {
		if CheckPostgresInit(JobResult{Stdout: []byte(out)}) == nil {
			t.Errorf("accepted invalid progress with length %d", len(out))
		}
	}
	for _, problem := range []string{
		shell, warning, warning + shell, pair + pair, pair + "\n",
		pair + "unrelated message\n", shell + "ignored" + warning,
		strings.TrimSuffix(pair, "\n"), strings.Replace(pair, "WARNING", "ERROR", 1),
		strings.Replace(pair, "locale:", "other:", 1), strings.Replace(pair, "[7]", "[x]", 1),
	} {
		if CheckPostgresInit(JobResult{Stdout: []byte(stdout), Stderr: []byte(problem)}) == nil {
			t.Errorf("accepted %q", problem)
		}
	}
	if CheckPostgresInit(JobResult{Stdout: []byte(stdout), Stderr: []byte(pair), ExitCode: 1}) == nil {
		t.Error("accepted a failed initializer")
	}
}

func TestPostgresControlDigest(t *testing.T) {
	volume := func(t *testing.T) *os.Root {
		t.Helper()
		dir := t.TempDir()
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(os.Chmod(dir, 0700))
		root, err := os.OpenRoot(dir)
		must(err)
		t.Cleanup(func() { root.Close() })
		must(root.Mkdir("cluster", 0700))
		must(root.Mkdir("cluster/global", 0700))
		must(root.WriteFile("cluster/PG_VERSION", []byte("17\n"), 0600))
		must(root.WriteFile("cluster/global/pg_control", []byte(strings.Repeat("a", 8192)), 0600))
		return root
	}
	const control = "cluster/global/pg_control"
	a, b := volume(t), volume(t)
	before, err := PostgresControlDigest(a)
	if err != nil || before != sha256.Sum256([]byte(strings.Repeat("a", 8192))) {
		t.Fatal(before, err)
	}
	if err := b.WriteFile(control, []byte(strings.Repeat("b", 8192)), 0600); err != nil {
		t.Fatal(err)
	}
	other, err := PostgresControlDigest(b)
	if err != nil || other == before {
		t.Fatal(other, err)
	}
	reopened, err := os.OpenRoot(a.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got, err := PostgresControlDigest(reopened); err != nil || got != before {
		t.Fatal(got, err)
	}

	for name, change := range map[string]func(*os.Root) error{
		"pid file":          func(r *os.Root) error { return r.WriteFile("cluster/postmaster.pid", []byte("42\n"), 0600) },
		"pid dangling link": func(r *os.Root) error { return r.Symlink("gone", "cluster/postmaster.pid") },
		"pid directory":     func(r *os.Root) error { return r.Mkdir("cluster/postmaster.pid", 0700) },
		"version mode":      func(r *os.Root) error { return r.Chmod("cluster/PG_VERSION", 0644) },
		"version link":      func(r *os.Root) error { return r.Link("cluster/PG_VERSION", "alias") },
		"root mode":         func(r *os.Root) error { return r.Chmod(".", 0755) },
		"global mode":       func(r *os.Root) error { return r.Chmod("cluster/global", 0755) },
		"missing":           func(r *os.Root) error { return r.Remove(control) },
		"wrong version":     func(r *os.Root) error { return r.WriteFile("cluster/PG_VERSION", []byte("16\n"), 0600) },
		"short":             func(r *os.Root) error { return r.WriteFile(control, []byte("short"), 0600) },
		"long":              func(r *os.Root) error { return r.WriteFile(control, make([]byte, 8193), 0600) },
		"mode":              func(r *os.Root) error { return r.Chmod(control, 0644) },
		"directory mode":    func(r *os.Root) error { return r.Chmod("cluster", 0755) },
		"hard link":         func(r *os.Root) error { return r.Link(control, "alias") },
		"directory link": func(r *os.Root) error {
			if err := r.Rename("cluster/global", "cluster/other"); err != nil {
				return err
			}
			return r.Symlink("other", "cluster/global")
		},
		"file link": func(r *os.Root) error {
			if err := r.Rename(control, "cluster/global/other"); err != nil {
				return err
			}
			return r.Symlink("other", control)
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := volume(t)
			if err := change(root); err != nil {
				t.Fatal(err)
			}
			if got, err := PostgresControlDigest(root); err == nil || got != [32]byte{} {
				t.Fatal(got, err)
			}
		})
	}
}
