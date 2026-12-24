package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// writeCloneDBFixture writes one instance's manifest.json + compose.json
// directly (no prepare/no Docker), with Files set to a path relative to
// root that's consistent across different roots ("compose.yaml" directly
// under root) - unlike writeSyntheticLegacyInstance (whose Files point
// into the state dir itself, unique per project hash), so two fixtures
// built from the same relative filename correctly satisfy
// sameProjectFiles.
func writeCloneDBFixture(t *testing.T, base, project, root, branch, composeJSON string) {
	t.Helper()
	root, err := identity.ResolvePath(root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, project)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(dir, "compose.json")
	if err := os.WriteFile(configPath, []byte(composeJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	hash, err := state.SHA256File(configPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest := &state.Manifest{
		Project: project, Root: root, Branch: branch, Hostname: project + ".localhost",
		Files: []string{filepath.Join(root, "compose.yaml")}, Inputs: map[string]string{}, ConfigSHA256: hash,
	}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), manifest); err != nil {
		t.Fatal(err)
	}
}

const cloneDBFixtureCompose = `{"services":{"db":{"image":"postgres:17"}},"volumes":{"pgdata":{"name":"pgdata-vol"}}}`

// TestCloneDBRefusesRunningSourceWithoutAllowRunning covers design.md D8:
// a running source must be refused (a copy of a running Postgres is not
// consistent) unless --allow-running is passed - checked before ever
// touching Docker volumes.
func TestCloneDBRefusesRunningSourceWithoutAllowRunning(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	targetRoot := filepath.Join(t.TempDir(), "target-checkout")
	srcRoot := filepath.Join(t.TempDir(), "src-checkout")
	writeCloneDBFixture(t, base, "sf-target-1", targetRoot, "main", cloneDBFixtureCompose)
	writeCloneDBFixture(t, base, "sf-source-1", srcRoot, "main", cloneDBFixtureCompose)
	t.Setenv("DOCKER_FAKE_PS", gcPSLine("sf-source-1", "running")+"\n")

	var out bytes.Buffer
	code, err := cmdCloneDB(&out, []string{"--from", "sf-source-1"}, targetRoot, "sf-target-1", filepath.Join(base, "sf-target-1"), base, t.TempDir())
	if code != 0 || err == nil || !strings.Contains(err.Error(), "source instance must be stopped") {
		t.Fatalf("code=%d err=%v", code, err)
	}
}

// TestCloneDBRefusesDifferentProject covers the same-project-by-relative-
// path guard.
func TestCloneDBRefusesDifferentProject(t *testing.T) {
	installFakeDocker(t)
	base := t.TempDir()
	targetRoot := filepath.Join(t.TempDir(), "target-checkout")
	srcRoot := filepath.Join(t.TempDir(), "src-checkout")
	writeCloneDBFixture(t, base, "sf-target-2", targetRoot, "main", cloneDBFixtureCompose)
	// A different relative Files entry (its own manifest, not via the
	// shared helper) - a different project's Compose file.
	root, _ := identity.ResolvePath(srcRoot)
	dir := filepath.Join(base, "sf-source-2")
	os.MkdirAll(dir, 0o700)
	os.WriteFile(filepath.Join(dir, "compose.json"), []byte(cloneDBFixtureCompose), 0o600)
	hash, _ := state.SHA256File(filepath.Join(dir, "compose.json"))
	state.WritePrivate(filepath.Join(dir, "manifest.json"), &state.Manifest{
		Project: "sf-source-2", Root: root, Branch: "main", Hostname: "sf-source-2.localhost",
		Files: []string{filepath.Join(root, "some-other-file.yaml")}, Inputs: map[string]string{}, ConfigSHA256: hash,
	})
	t.Setenv("DOCKER_FAKE_PS", "")

	var out bytes.Buffer
	code, err := cmdCloneDB(&out, []string{"--from", "sf-source-2"}, targetRoot, "sf-target-2", filepath.Join(base, "sf-target-2"), base, t.TempDir())
	if code != 0 || err == nil || !strings.Contains(err.Error(), "different project") {
		t.Fatalf("code=%d err=%v", code, err)
	}
}

func TestSameProjectFilesMatchesByRelativePath(t *testing.T) {
	if !sameProjectFiles(
		"/checkouts/repo-branchA", []string{"/checkouts/repo-branchA/docker-compose.yml"},
		"/checkouts/repo-branchB", []string{"/checkouts/repo-branchB/docker-compose.yml"},
	) {
		t.Fatal("expected the same repo-relative file to match across different roots")
	}
}

func TestSameProjectFilesRejectsDifferentProject(t *testing.T) {
	if sameProjectFiles(
		"/checkouts/repo-a", []string{"/checkouts/repo-a/docker-compose.yml"},
		"/checkouts/repo-b", []string{"/checkouts/repo-b/compose.yaml"},
	) {
		t.Fatal("expected a different relative filename to refuse")
	}
}

func TestSameProjectFilesRejectsEmpty(t *testing.T) {
	if sameProjectFiles("/a", nil, "/b", nil) {
		t.Fatal("expected no files at all to refuse, not match")
	}
}

func TestDefaultDataVolumeFromLabel(t *testing.T) {
	model := map[string]interface{}{
		"services": map[string]interface{}{
			"db": map[string]interface{}{
				"labels": map[string]interface{}{"io.stackfork.data": "mydata"},
			},
		},
	}
	name, err := defaultDataVolume(model)
	if err != nil || name != "mydata" {
		t.Fatalf("name=%q err=%v", name, err)
	}
}

func TestDefaultDataVolumeFromKnownPath(t *testing.T) {
	model := map[string]interface{}{
		"services": map[string]interface{}{
			"db": map[string]interface{}{
				"volumes": []interface{}{
					map[string]interface{}{"source": "pgdata", "target": "/var/lib/postgresql/data"},
				},
			},
		},
	}
	name, err := defaultDataVolume(model)
	if err != nil || name != "pgdata" {
		t.Fatalf("name=%q err=%v", name, err)
	}
}

func TestDefaultDataVolumeRefusesAmbiguous(t *testing.T) {
	model := map[string]interface{}{
		"services": map[string]interface{}{
			"db":    map[string]interface{}{"volumes": []interface{}{map[string]interface{}{"source": "pgdata", "target": "/var/lib/postgresql/data"}}},
			"other": map[string]interface{}{"volumes": []interface{}{map[string]interface{}{"source": "mysqldata", "target": "/var/lib/mysql"}}},
		},
	}
	if _, err := defaultDataVolume(model); err == nil {
		t.Fatal("expected refusal for two candidate data volumes")
	}
}

func TestDefaultDataVolumeRefusesNone(t *testing.T) {
	model := map[string]interface{}{"services": map[string]interface{}{
		"web": map[string]interface{}{"volumes": []interface{}{map[string]interface{}{"source": "web_modules", "target": "/app/node_modules"}}},
	}}
	if _, err := defaultDataVolume(model); err == nil {
		t.Fatal("expected refusal with no known-path candidate")
	}
}

func TestVolumeDockerNameReadsNormalizedName(t *testing.T) {
	model := map[string]interface{}{
		"volumes": map[string]interface{}{
			"pgdata": map[string]interface{}{"name": "sf-myproj-abc123_pgdata"},
		},
	}
	name, ok := volumeDockerName(model, "pgdata")
	if !ok || name != "sf-myproj-abc123_pgdata" {
		t.Fatalf("name=%q ok=%v", name, ok)
	}
}

func TestVolumeDockerNameMissing(t *testing.T) {
	model := map[string]interface{}{"volumes": map[string]interface{}{}}
	if _, ok := volumeDockerName(model, "pgdata"); ok {
		t.Fatal("expected not-found for a volume that isn't declared")
	}
}

func TestCloneDBMissingManifest(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	missing := errors.New("not prepared")
	if _, _, err := lockCloneInstance(dir, missing); err != missing {
		t.Fatalf("missing directory: %v", err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := lockCloneInstance(dir, missing); err != missing {
		t.Fatalf("missing manifest: %v", err)
	}
	if state.Held(filepath.Join(dir, ".lock")) {
		t.Fatal("missing manifest left the instance locked")
	}
}

func TestCloneDBInstanceLocks(t *testing.T) {
	base := t.TempDir()
	const source, target = "sf-source-1", "sf-target-1"
	src, dst := filepath.Join(base, source), filepath.Join(base, target)
	for _, name := range []string{source, target} {
		model := strings.Replace(cloneDBFixtureCompose, "pgdata-vol", name+"-data", 1)
		writeCloneDBFixture(t, base, name, filepath.Join(base, name+"-checkout"), "main", model)
	}
	if err := (state.Idle{Minutes: 1, Containers: []string{"db"}}).Save(src); err != nil {
		t.Fatal(err)
	}
	// Signal only once the volume copy itself starts, after both the
	// running-source check and the empty-target check.
	bin := t.TempDir()
	t.Setenv("CLONE_TEST", filepath.ToSlash(bin))
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), `#!/bin/sh
set -eu
cd "$CLONE_TEST"
echo "$1" >> calls
case "$*" in
  *:/from:ro*)
    : "${COPY_EXIT:?unexpected copy}"
    : > copying
    i=0
    until test -e release; do
      i=$((i+1))
      test "$i" -lt 500 || exit 2
      sleep 0.01
    done
    exit "$COPY_EXIT" ;;
esac
`)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	clone := func() error {
		var out bytes.Buffer
		_, err := cmdCloneDB(&out, []string{"--from", source, "--volume", "pgdata"}, base, target, dst, base, base)
		return err
	}
	checkReleased := func(t *testing.T) {
		t.Helper()
		for _, dir := range []string{src, dst} {
			if state.Held(filepath.Join(dir, ".lock")) {
				t.Errorf("lock still held for %s", dir)
			}
			if lock, err := state.TryLock(filepath.Join(dir, ".clone.lock")); err != nil {
				t.Errorf("copy lock still held for %s: %v", dir, err)
			} else {
				lock.Release()
			}
		}
		p, err := state.ReadIdle(src)
		if err != nil || !p.Sleeping() {
			t.Fatalf("source did not stay asleep: %+v, %v", p, err)
		}
	}
	for _, dir := range []string{src, dst} {
		t.Run("busy "+filepath.Base(dir), func(t *testing.T) {
			lock, err := state.AcquireLock(filepath.Join(dir, ".lock"))
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- clone() }()
			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				lock.Release()
				t.Fatalf("waited on busy instance, then returned %v", <-done)
			}
			lock.Release()
			if !errors.Is(err, state.ErrLocked) || !strings.Contains(err.Error(), filepath.Base(dir)) {
				t.Errorf("expected busy instance, got %v", err)
			}
			if _, err := os.Stat(filepath.Join(bin, "calls")); !os.IsNotExist(err) {
				t.Error("contacted Docker on contention")
			}
			checkReleased(t)
		})
	}
	for _, dir := range []string{src, dst} {
		t.Run("work first "+filepath.Base(dir), func(t *testing.T) {
			if err := (state.Idle{}).Save(dir); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := (state.Idle{Minutes: 1, Containers: []string{"db"}}).Save(src); err != nil {
					t.Error(err)
				}
			}()
			release, err := lifecycle.HoldWork(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer release()
			if err := clone(); !errors.Is(err, state.ErrLocked) {
				t.Errorf("copy admitted during one-off work on %s: %v", dir, err)
			}
			if _, err := os.Stat(filepath.Join(bin, "calls")); !os.IsNotExist(err) {
				t.Error("contacted Docker during one-off work")
			}
		})
		checkReleased(t)
	}
	for _, exit := range []string{"1", "0"} {
		t.Run("copy exit "+exit, func(t *testing.T) {
			t.Setenv("COPY_EXIT", exit)
			copying, release := filepath.Join(bin, "copying"), filepath.Join(bin, "release")
			done := make(chan error, 1)
			go func() { done <- clone() }()
			deadline := time.Now().Add(5 * time.Second)
			for {
				if _, err := os.Stat(copying); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("copy exited before barrier: %v", err)
				case <-time.After(10 * time.Millisecond):
				}
				if time.Now().After(deadline) {
					t.Error("copy never reached barrier")
					break
				}
			}
			for _, dir := range []string{src, dst} {
				if !state.Held(filepath.Join(dir, ".lock")) {
					t.Errorf("unlocked during copy: %s", filepath.Base(dir))
				}
				if releaseWork, err := lifecycle.HoldWork(dir); err == nil {
					releaseWork()
					t.Errorf("one-off work admitted during copy: %s", filepath.Base(dir))
				} else if !errors.Is(err, state.ErrLocked) {
					t.Errorf("expected copy lock on %s, got %v", filepath.Base(dir), err)
				}
			}
			if err := os.WriteFile(release, nil, 0600); err != nil {
				t.Error(err)
			}
			err := <-done
			for _, path := range []string{copying, release} {
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if exit == "0" && err != nil || exit == "1" && (err == nil || !strings.Contains(err.Error(), "copying ")) {
				t.Fatalf("unexpected copy result: %v", err)
			}
			checkReleased(t)
			m, err := state.ReadManifest(filepath.Join(dst, "manifest.json"))
			if err != nil || m == nil || (m.Seeded != nil && *m.Seeded) != (exit == "0") {
				t.Fatalf("unexpected seed marker after copy exit %s: %v", exit, err)
			}
		})
	}
}

func TestCloneDBRunningTarget(t *testing.T) {
	const source, target = "sf-source-1", "sf-target-1"
	running := func(project string) string {
		return strings.Replace(gcPSLine(project, "running"), "service=web", "service=db", 1)
	}
	src, dst := running(source), running(target)
	both := src + "\n" + dst
	const busy = "target instance must be stopped"
	legacy := strings.Replace(gcPSLine(target, "paused"), "io.stackfork.root", "io.isolated-dev.root", 1)
	const overrides = "--replace --allow-running"
	for _, tc := range []struct {
		name, rows, flags, wantErr, calls string
	}{
		{"target", dst, "", busy, "ps"},
		{"replace", dst, "--replace", busy, "ps"},
		{"source override", dst, "--allow-running", busy, "ps"},
		{"both flags", dst, overrides, busy, "ps"},
		{"other target service", gcPSLine(target, "running"), "--replace", busy, "ps"},
		{"both running", both, overrides, busy, "ps"},
		{"paused", gcPSLine(target, "paused"), overrides, busy, "ps"},
		{"restarting", gcPSLine(target, "restarting"), "--replace", busy, "ps"},
		{"mixed", gcPSLine(target, "paused") + "\n" + gcPSLine(target, "exited"), overrides, busy, "ps"},
		{"legacy", legacy, overrides, busy, "ps"},
		{"unknown state", gcPSLine(target, "unknown"), overrides, busy, "ps"},
		{"missing state", gcPSLine(target, ""), overrides, busy, "ps"},
		{"invalid row", gcPSLine(target, "exited") + "\n{", overrides, "docker ps", "ps"},
		{"created", gcPSLine(target, "created"), "--replace", "", "ps inspect check copy"},
		{"restarting source", gcPSLine(source, "restarting"), "--replace", "source instance must be stopped", "ps"},
		{"allowed paused source", gcPSLine(source, "paused"), overrides, "", "ps inspect check copy"},
		{"source", src, "--replace", "source instance must be stopped", "ps"},
		{"allowed source", src, overrides, "", "ps inspect check copy"},
		{"inventory failure", "error", overrides, "docker ps", "ps"},
		{"nonempty", "", "--allow-running", "not empty", "ps inspect check"},
		{"stopped", gcPSLine(target, "exited"), "--replace", "", "ps inspect check copy"},
		{"unrelated", running("sf-other-1"), "--replace", "", "ps inspect check copy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, bin := t.TempDir(), t.TempDir()
			for _, name := range []string{source, target} {
				model := strings.Replace(cloneDBFixtureCompose, "pgdata-vol", name+"-data", 1)
				writeCloneDBFixture(t, base, name, filepath.Join(base, name+"-checkout"), "main", model)
			}
			// Report a nonempty volume. The fake records a copy without
			// executing any part of the helper's shell command.
			testsupport.FakeExe(t, filepath.Join(bin, "docker"), `#!/bin/sh
set -eu
case "$*" in
  ps*) echo ps >> "$CALLS"
       test "${ROWS-}" != error || exit 1
       echo "${ROWS-}" ;;
  "volume inspect -- sf-source-1-data") echo inspect >> "$CALLS" ;;
  *:/v:ro*) echo check >> "$CALLS"; echo PG_VERSION ;;
  *:/from:ro*) echo copy >> "$CALLS" ;;
  *) exit 2 ;;
esac
`)
			log := filepath.Join(bin, "calls")
			t.Setenv("CALLS", filepath.ToSlash(log))
			t.Setenv("ROWS", tc.rows)
			t.Setenv("PATH", bin)
			args := append([]string{"--from", source, "--volume", "pgdata"}, strings.Fields(tc.flags)...)
			var out bytes.Buffer
			dir := filepath.Join(base, target)
			code, err := cmdCloneDB(&out, args, base, target, dir, base, base)
			if code != 0 || (tc.wantErr == "" && err != nil) ||
				(tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr))) {
				t.Errorf("want %q, got code %d, error %v", tc.wantErr, code, err)
			}
			got, err := os.ReadFile(log)
			if err != nil || strings.Join(strings.Fields(string(got)), " ") != tc.calls {
				t.Errorf("want Docker calls %q, got %q (%v)", tc.calls, got, err)
			}
			m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
			if err != nil || m == nil || (m.Seeded != nil && *m.Seeded) != (tc.wantErr == "") {
				t.Errorf("unexpected target seed marker: %v", err)
			}
			for _, name := range []string{source, target} {
				if state.Held(filepath.Join(base, name, ".lock")) {
					t.Errorf("lock still held for %s", name)
				}
			}
		})
	}
}

// TestCloneDBSourceRead runs the copy script against shell functions.
// No volume is mounted. The marker stands in for the target contents.
func TestCloneDBSourceRead(t *testing.T) {
	const source, target = "sf-source-1", "sf-target-1"
	for _, tc := range []struct {
		name, wantErr, calls string
	}{
		{"missing", "source volume", "inspect"},
		{"same", "same volume", ""},
		{"empty", "empty", "inspect check list"},
		{"unreadable", "copying", "inspect check list"},
		{"archive", "copying", "inspect check list archive"},
		{"whitespace", "not empty", "inspect check"},
		{"populated", "", "inspect check list archive clear extract"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, bin := t.TempDir(), t.TempDir()
			for _, name := range []string{source, target} {
				volume := name + "-data"
				if tc.name == "same" {
					volume = target + "-data"
				}
				model := strings.Replace(cloneDBFixtureCompose, "pgdata-vol", volume, 1)
				writeCloneDBFixture(t, base, name, filepath.Join(base, name+"-checkout"), "main", model)
			}
			testsupport.FakeExe(t, filepath.Join(bin, "docker"), `#!/bin/sh
set -eu
cd "$FIXTURE"
case "$*" in
  ps*) exit 0 ;;
  "volume inspect -- sf-source-1-data")
    echo inspect >> calls
    test "$MODE" != missing ;;
  *sf-target-1-data:/v:ro*)
    echo check >> calls
    if test "$MODE" = whitespace; then echo " "; else echo old; fi ;;
  *:/from:ro*sf-target-1-data:/to*)
    # Restrict external commands to the fixture directory. Simulate the
    # helper tools and log the exact order, including partial read errors.
    PATH="$FIXTURE"
    ls() {
      echo list >> calls
      test "$*" = "-A /from" || exit 21
      if test "$MODE" != empty; then echo .data; fi
      test "$MODE" != unreadable
    }
    tar() {
      case "$*" in
        "-cf /tmp/source.tar -C /from .")
          echo archive >> calls
          test "$MODE" != archive ;;
        "-xf /tmp/source.tar -C /to")
          echo extract >> calls
          echo new > marker ;;
        *) exit 22 ;;
      esac
    }
    rm() { echo clear >> calls; echo cleared > marker; }
    printf '%s\n' "${10}" > helper
    set +eu
    . ./helper ;;
  *) exit 23 ;;
esac
`)
			t.Setenv("FIXTURE", filepath.ToSlash(bin))
			t.Setenv("MODE", tc.name)
			t.Setenv("PATH", bin)
			read := func(path string) string {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			for name, value := range map[string]string{"marker": "old\n", "calls": ""} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			dst := filepath.Join(base, target)
			manifest := filepath.Join(dst, "manifest.json")
			before := read(manifest)
			args := []string{"--from", source, "--volume", "pgdata", "--allow-running"}
			if tc.name != "whitespace" {
				args = append(args, "--replace")
			}
			var out bytes.Buffer
			_, err := cmdCloneDB(&out, args, base, target, dst, base, base)
			if got := strings.Join(strings.Fields(read(filepath.Join(bin, "calls"))), " "); got != tc.calls {
				t.Errorf("want %q, got %q", tc.calls, got)
			}
			marker := read(filepath.Join(bin, "marker"))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || out.Len() != 0 {
					t.Errorf("expected %q, got %v, %q", tc.wantErr, err, out.String())
				}
				if marker != "old\n" || read(manifest) != before {
					t.Error("changed target or seed state on refusal")
				}
				return
			}
			m, readErr := state.ReadManifest(manifest)
			if err != nil || marker != "new\n" || readErr != nil || m == nil || m.Seeded == nil || !*m.Seeded {
				t.Fatalf("copy failed: %v, marker %q, manifest error %v", err, marker, readErr)
			}
		})
	}
}
