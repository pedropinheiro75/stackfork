package cli

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

func TestCloneDBConcurrentDump(t *testing.T) {
	const project = "sf-target-1"
	for _, phase := range []string{"count", "restore", "seed"} {
		t.Run(phase, func(t *testing.T) {
			base, bin := t.TempDir(), t.TempDir()
			dir := filepath.Join(base, project)
			writeCloneDBFixture(t, base, project, base, "main", cloneDBFixtureCompose)
			dump := filepath.Join(base, "data.sql")
			if err := os.WriteFile(dump, []byte("SELECT 1;"), 0o600); err != nil {
				t.Fatal(err)
			}
			testsupport.FakeExe(t, filepath.Join(bin, "docker"), `#!/bin/sh
set -eu
cd "$DUMP_TEST"
case "$*" in
  ps*) echo "$ROW"; exit 0 ;;
  *"select count("* ) step=count ;;
  *" psql "*) step=restore ;;
  *) exit 2 ;;
esac
echo "$step" >> calls
if [ "$step" = "$HOLD" ] && [ ! -e reached ]; then
  : > reached
  i=0
  until test -e release; do
    i=$((i+1))
    test "$i" -lt 500 || exit 2
    sleep 0.02
  done
fi
if [ "$step" = count ]; then
  echo 0
else
  cat >/dev/null
  if [ "$HOLD" = fail ]; then echo "restore failed" >&2; exit 7; fi
fi
`)
			t.Setenv("DUMP_TEST", filepath.ToSlash(bin))
			t.Setenv("ROW", gcPSLine(project, "running"))
			t.Setenv("HOLD", phase)
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			restore := func(flags ...string) error {
				args := append([]string{"--from-dump", dump}, flags...)
				_, err := cmdCloneDB(io.Discard, args, base, project, dir, base, base)
				return err
			}
			if phase == "seed" {
				// A host seed step runs under its parent's instance lock.
				parent, err := state.TryLock(filepath.Join(dir, ".lock"))
				if err != nil {
					t.Fatal(err)
				}
				defer parent.Release()
				t.Setenv("HOLD", "fail")
				if err := restore(); err == nil || !strings.Contains(err.Error(), "restore failed") {
					t.Errorf("expected simulated restore failure under seed lock, got %v", err)
				}
				t.Setenv("HOLD", phase)
				if err := restore(); err != nil {
					t.Errorf("retry under seed lock: %v", err)
				}
				return
			}
			first := make(chan error, 1)
			go func() { first <- restore() }()
			defer func() {
				if err := os.WriteFile(filepath.Join(bin, "release"), nil, 0o600); err != nil {
					t.Error(err)
				}
				if err := <-first; err != nil {
					t.Errorf("first restore: %v", err)
				}
				if err := restore(); err != nil {
					t.Errorf("retry after release: %v", err)
				}
			}()
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, err := os.Stat(filepath.Join(bin, "reached")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("first restore did not reach " + phase)
				}
				time.Sleep(10 * time.Millisecond)
			}
			for _, flags := range [][]string{nil, {"--replace"}} {
				if err := restore(flags...); !errors.Is(err, state.ErrLocked) || !strings.Contains(err.Error(), project) {
					t.Errorf("expected busy instance for %v, got %v", flags, err)
				}
			}
			want := "count"
			if phase == "restore" {
				want += " restore"
			}
			calls, err := os.ReadFile(filepath.Join(bin, "calls"))
			if err != nil || strings.Join(strings.Fields(string(calls)), " ") != want {
				t.Errorf("unexpected database calls %q (%v)", calls, err)
			}
		})
	}
}

func TestCloneDBDumpBeforeReset(t *testing.T) {
	compress := func(data string) []byte {
		t.Helper()
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		if _, err := io.WriteString(w, data); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	const bom = "\uFEFF"
	const sql = "SELECT 1;\n"
	const custom = "PGDMP\x00data"
	large := strings.Repeat(sql, 10000)
	padded := strings.Repeat(" ", 65536) + sql
	// Each gzip member delivers one byte of the leading BOM in a separate read.
	splitBOM := bytes.Join([][]byte{compress("\xef"), compress("\xbb"), compress("\xbf")}, nil)
	padding := strings.Repeat("\x00 \t\r\n\v\f", 10000)
	bad := compress(large)
	bad[len(bad)-8] ^= 1 // Invalid CRC after several buffers of valid SQL.
	for _, tc := range []struct {
		name, suffix             string
		data                     []byte
		tables                   string
		replace                  bool
		wantErr, calls, restored string
	}{
		{"empty", ".sql", nil, "1", true, "reading dump", "", ""},
		{"blank", ".sql", []byte(" \n\t\r"), "1", true, "reading dump", "", ""},
		{"BOM", ".sql", []byte(bom), "1", true, "empty dump", "", ""},
		{"NUL", ".sql", []byte("\x00\x00"), "1", true, "empty dump", "", ""},
		{"padded BOM", ".sql", []byte(bom + padding), "1", true, "empty dump", "", ""},
		{"NUL gzip", ".gz", compress("\x00"), "1", true, "empty dump", "", ""},
		{"split BOM gzip", "", splitBOM, "1", true, "empty dump", "", ""},
		{"empty gzip", ".gz", compress(""), "1", true, "reading dump", "", ""},
		{"checksum", ".gz", bad, "1", true, "reading dump", "", ""},
		{"truncated", ".gz", bad[:len(bad)-8], "1", true, "reading dump", "", ""},
		{"unnamed checksum", "", bad, "1", true, "reading dump", "", ""},
		{"unnamed empty", "", compress(""), "1", true, "reading dump", "", ""},
		{"unnamed gzip", ".sql", compress(sql), "1", true, "", "count reset psql", sql},
		{"unnamed custom", "", compress(custom), "1", true, "", "count reset pg_restore", custom},
		{"empty target", ".gz", bad, "0", false, "reading dump", "", ""},
		{"protected", ".sql", []byte(sql), "1", false, "not empty", "count", ""},
		{"BOM SQL", ".sql", []byte(bom + sql), "1", true, "", "count reset psql", bom + sql},
		{"split BOM SQL", ".gz", append(splitBOM, compress(sql)...), "1", true, "", "count reset psql", bom + sql},
		{"partial BOM", ".sql", []byte("\xef\xbb"), "0", false, "", "count psql", "\xef\xbb"},
		{"plain", ".sql", []byte(sql), "1", true, "", "count reset psql", sql},
		{"short", ".sql", []byte("\\dt\n"), "0", false, "", "count psql", "\\dt\n"},
		{"padded", ".sql", []byte(padded), "0", false, "", "count psql", padded},
		{"gzip", ".GZ", compress(large), "0", false, "", "count psql", large},
		{"custom", ".gz", compress(custom), "1", true, "", "count reset pg_restore", custom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const project = "sf-target-1"
			base, bin := t.TempDir(), t.TempDir()
			writeCloneDBFixture(t, base, project, base, "main", cloneDBFixtureCompose)
			dir := filepath.Join(base, project)
			manifest := filepath.Join(dir, "manifest.json")
			before, err := os.ReadFile(manifest)
			if err != nil {
				t.Fatal(err)
			}
			dump := filepath.Join(base, "input"+tc.suffix)
			if err := os.WriteFile(dump, tc.data, 0o600); err != nil {
				t.Fatal(err)
			}
			testsupport.FakeExe(t, filepath.Join(bin, "docker"), `#!/bin/sh
set -eu
case "$*" in
  ps*) echo "$ROW" ;;
  *"select count("* ) echo count >> "$CALLS"; echo "$TABLES" ;;
  *"DROP SCHEMA"*) echo reset >> "$CALLS" ;;
  *" pg_restore "*) echo pg_restore >> "$CALLS"; /bin/cat > "$RESTORED" ;;
  *" psql "*) echo psql >> "$CALLS"; /bin/cat > "$RESTORED" ;;
  *) exit 2 ;;
esac
`)
			t.Setenv("PATH", bin)
			t.Setenv("ROW", gcPSLine(project, "running"))
			t.Setenv("TABLES", tc.tables)
			t.Setenv("CALLS", filepath.ToSlash(filepath.Join(bin, "calls")))
			t.Setenv("RESTORED", filepath.ToSlash(filepath.Join(bin, "restored")))
			args := []string{"--from-dump", dump}
			if tc.replace {
				args = append(args, "--replace")
			}
			var out bytes.Buffer
			_, err = cmdCloneDB(&out, args, base, project, dir, base, base)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(filepath.Join(bin, "restored"))
				if err != nil || string(got) != tc.restored {
					t.Errorf("wrong restore stream (%d bytes, %v)", len(got), err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) || out.Len() != 0 {
				t.Errorf("expected %q, got error %v, stdout %q", tc.wantErr, err, out.String())
			}
			calls, err := os.ReadFile(filepath.Join(bin, "calls"))
			if err != nil && !os.IsNotExist(err) || strings.Join(strings.Fields(string(calls)), " ") != tc.calls {
				t.Errorf("expected calls %q, got %q (%v)", tc.calls, calls, err)
			}
			if tc.wantErr != "" {
				after, err := os.ReadFile(manifest)
				if err != nil || !bytes.Equal(before, after) {
					t.Errorf("manifest changed on refusal (read error %v)", err)
				}
				return
			}
			m, err := state.ReadManifest(manifest)
			if err != nil || m == nil || m.Seeded == nil || !*m.Seeded {
				t.Errorf("unexpected seed marker: %v", err)
			}
		})
	}
}

func TestCloneDBFromDumpAndFromMutuallyExclusive(t *testing.T) {
	installFakeDocker(t)
	root := initRepo(t)
	os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(fixtureCompose), 0o600)
	stateDir := filepath.Join(t.TempDir(), "state")
	runCLI(t, "--root", root, "--state-dir", stateDir, "prepare", "-f", filepath.Join(root, "compose.yaml"))

	_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "clone-db",
		"--from", "sf-other-1", "--from-dump", "seed.sql")
	if code == 0 || !strings.Contains(stderr, "mutually exclusive") {
		t.Fatalf("expected a mutually-exclusive refusal, got code=%d stderr=%s", code, stderr)
	}
}

func TestCloneDBFromDumpRequiresPreparedStack(t *testing.T) {
	installFakeDocker(t)
	root := initRepo(t)
	stateDir := filepath.Join(t.TempDir(), "state")
	dump := filepath.Join(t.TempDir(), "seed.sql")
	os.WriteFile(dump, []byte("select 1;"), 0o600)

	_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "clone-db", "--from-dump", dump)
	if code == 0 || !strings.Contains(stderr, "prepare") {
		t.Fatalf("expected a refusal naming prepare, got code=%d stderr=%s", code, stderr)
	}
}

func TestCloneDBFromDumpRefusesWhenNotRunning(t *testing.T) {
	installFakeDocker(t)
	root := initRepo(t)
	os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(fixtureCompose), 0o600)
	stateDir := filepath.Join(t.TempDir(), "state")
	runCLI(t, "--root", root, "--state-dir", stateDir, "prepare", "-f", filepath.Join(root, "compose.yaml"))
	dump := filepath.Join(t.TempDir(), "seed.sql")
	os.WriteFile(dump, []byte("select 1;"), 0o600)

	_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "clone-db", "--from-dump", dump)
	if code == 0 || !strings.Contains(stderr, "not running") {
		t.Fatalf("expected a refusal naming it not running, got code=%d stderr=%s", code, stderr)
	}
}

func TestCloneDBFromDumpMissingFileRefuses(t *testing.T) {
	installFakeDocker(t)
	root := initRepo(t)
	os.WriteFile(filepath.Join(root, "compose.yaml"), []byte(fixtureCompose), 0o600)
	stateDir := filepath.Join(t.TempDir(), "state")
	runCLI(t, "--root", root, "--state-dir", stateDir, "prepare", "-f", filepath.Join(root, "compose.yaml"))

	_, stderr, code := runCLI(t, "--root", root, "--state-dir", stateDir, "clone-db",
		"--from-dump", filepath.Join(t.TempDir(), "does-not-exist.sql"))
	if code == 0 || stderr == "" {
		t.Fatalf("expected a refusal for a missing dump file, got code=%d stderr=%s", code, stderr)
	}
}

func TestOpenDumpContentGzipLink(t *testing.T) {
	for _, names := range [][2]string{{"backup.sql.gz", "snapshot"}, {"backup", "snapshot.gz"}} {
		t.Run(names[0], func(t *testing.T) {
			dir := t.TempDir()
			link, target := filepath.Join(dir, names[0]), filepath.Join(dir, names[1])
			if err := os.WriteFile(target, []byte("damaged header"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			_, _, cleanup, err := openDumpContent(link)
			if err == nil {
				cleanup()
				t.Fatal("accepted raw bytes under a gzip name")
			}
			if !strings.Contains(err.Error(), "gzip") {
				t.Fatalf("unexpected refusal: %v", err)
			}
		})
	}
}

// TestOpenDumpContentDetectsFormatsWithoutTrustingExtension: magic-byte
// sniffing, not the filename, decides plain-SQL vs Postgres custom-format
// - and .gz transparently decompresses either way, with nothing ever
// written to a temp file.
func TestOpenDumpContentDetectsFormatsWithoutTrustingExtension(t *testing.T) {
	dir := t.TempDir()

	plain := filepath.Join(dir, "seed.sql")
	os.WriteFile(plain, []byte("select 1;\n"), 0o600)
	content, isCustom, cleanup, err := openDumpContent(plain)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if isCustom {
		t.Error("plain SQL misdetected as custom-format")
	}
	got, _ := io.ReadAll(content)
	if string(got) != "select 1;\n" {
		t.Errorf("plain content mismatch: %q", got)
	}

	custom := filepath.Join(dir, "seed.dump")
	os.WriteFile(custom, append([]byte(pgCustomFormatMagic), []byte("...binary...")...), 0o600)
	_, isCustom, cleanup2, err := openDumpContent(custom)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup2()
	if !isCustom {
		t.Error("PGDMP-prefixed content not detected as custom-format")
	}

	gz := filepath.Join(dir, "seed.sql.gz")
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	gw.Write([]byte("insert into widgets values (1);\n"))
	gw.Close()
	os.WriteFile(gz, buf.Bytes(), 0o600)
	content, isCustom, cleanup3, err := openDumpContent(gz)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup3()
	if isCustom {
		t.Error("gzipped plain SQL misdetected as custom-format")
	}
	got, _ = io.ReadAll(content)
	if string(got) != "insert into widgets values (1);\n" {
		t.Errorf("decompressed content mismatch: %q", got)
	}
}

func TestResolveDBServiceAutoDetectsSingleCandidate(t *testing.T) {
	model := map[string]interface{}{"services": map[string]interface{}{
		"db":    map[string]interface{}{"image": "postgres:17"},
		"cache": map[string]interface{}{"image": "redis:7"},
	}}
	name, kind, err := resolveDBService(model, "")
	if err != nil {
		t.Fatal(err)
	}
	if name != "db" || kind != "postgres" {
		t.Errorf("got name=%q kind=%q", name, kind)
	}
}

func TestResolveDBServiceAmbiguousRefusesClearly(t *testing.T) {
	model := map[string]interface{}{"services": map[string]interface{}{
		"db1": map[string]interface{}{"image": "postgres:17"},
		"db2": map[string]interface{}{"image": "mysql:8"},
	}}
	_, _, err := resolveDBService(model, "")
	if err == nil || !strings.Contains(err.Error(), "db1") || !strings.Contains(err.Error(), "db2") {
		t.Fatalf("expected a refusal naming both candidates, got %v", err)
	}
}

func TestResolveDBServiceNoneRefusesClearly(t *testing.T) {
	model := map[string]interface{}{"services": map[string]interface{}{
		"cache": map[string]interface{}{"image": "redis:7"},
	}}
	_, _, err := resolveDBService(model, "")
	if err == nil || !strings.Contains(err.Error(), "--service") {
		t.Fatalf("expected a refusal suggesting --service, got %v", err)
	}
}

func TestResolveDBNameDefaultsForPostgresRefusesForMySQL(t *testing.T) {
	pgRaw := map[string]interface{}{"environment": map[string]interface{}{"POSTGRES_USER": "appuser"}}
	name, err := resolveDBName("postgres", pgRaw, "")
	if err != nil || name != "appuser" {
		t.Fatalf("expected the postgres user as the default db name, got %q err=%v", name, err)
	}

	mysqlRaw := map[string]interface{}{"environment": map[string]interface{}{}}
	_, err = resolveDBName("mysql", mysqlRaw, "")
	if err == nil || !strings.Contains(err.Error(), "--database") {
		t.Fatalf("expected a refusal suggesting --database for mysql with no MYSQL_DATABASE, got %v", err)
	}

	name, err = resolveDBName("mysql", mysqlRaw, "explicit")
	if err != nil || name != "explicit" {
		t.Fatalf("expected --database to win, got %q err=%v", name, err)
	}
}
