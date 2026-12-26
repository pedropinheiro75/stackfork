package dashboard

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// cleanupNow is a time a day ahead of the clock. An entry that a test makes
// and leaves alone, such as a link, is then old too, so only its type can
// save it.
func cleanupNow() time.Time {
	return time.Now().Add(24 * time.Hour).Truncate(time.Second)
}

func writeLaunchFile(t *testing.T, path string, modTime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatal(err)
	}
}

func assertKept(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("%s should stay: %v", path, err)
	}
}

func assertRemoved(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("%s should be gone, got %v", path, err)
	}
}

// Only launch files that are more than an hour old go: the macOS script, and
// the launcher and the prompt of Windows.
func TestRemoveOldLaunchFilesByNameAndAge(t *testing.T) {
	now := cleanupNow()
	for _, c := range []struct {
		name string
		age  time.Duration
		kept bool
	}{
		{"learn-1.command", 2 * time.Hour, false},
		{"learn-2.ps1", 2 * time.Hour, false},
		{"learn-2.prompt.txt", 2 * time.Hour, false},
		{"learn-3.command", time.Hour + time.Second, false},
		{"learn-4.command", time.Hour, true},
		{"learn-5.command", time.Hour - time.Second, true},
		{"learn-6.command", 0, true},
		{"learn-7.command", -time.Hour, true},
		{"notes.txt", 2 * time.Hour, true},
		{"learn.command", 2 * time.Hour, true},
		{"relearn-1.command", 2 * time.Hour, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, c.name)
			writeLaunchFile(t, path, now.Add(-c.age))
			removeOldLaunchFiles(dir, now)
			if c.kept {
				assertKept(t, path)
			} else {
				assertRemoved(t, path)
			}
		})
	}
}

// The state directory is a path and not a pattern: what is in state1 is not
// in state[1], and a bracket that nothing closes does not stop the cleanup.
func TestRemoveOldLaunchFilesReadsTheStateDirectoryLiterally(t *testing.T) {
	now := cleanupNow()
	for _, stateDir := range []string{"state", "state[1]", "state[1"} {
		t.Run(stateDir, func(t *testing.T) {
			parent := t.TempDir()
			launchDir := filepath.Join(parent, stateDir, "agent-launch")
			old := filepath.Join(launchDir, "learn-1.command")
			fresh := filepath.Join(launchDir, "learn-2.command")
			decoy := filepath.Join(parent, "state1", "agent-launch", "learn-1.command")
			writeLaunchFile(t, old, now.Add(-2*time.Hour))
			writeLaunchFile(t, fresh, now)
			writeLaunchFile(t, decoy, now.Add(-2*time.Hour))

			removeOldLaunchFiles(launchDir, now)

			assertRemoved(t, old)
			assertKept(t, fresh)
			assertKept(t, decoy)
		})
	}
}

// An old directory with the name of a launch file stays, and the cleanup goes
// on to the files after it.
func TestRemoveOldLaunchFilesKeepsDirectories(t *testing.T) {
	now := cleanupNow()
	dir := t.TempDir()
	// Empty, so that os.Remove could delete it.
	sub := filepath.Join(dir, "learn-1")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(sub, now.Add(-2*time.Hour), now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "learn-2.command")
	writeLaunchFile(t, old, now.Add(-2*time.Hour))

	removeOldLaunchFiles(dir, now)

	assertKept(t, sub)
	assertRemoved(t, old)
}

// An old link stays, and so does the old file that it points to.
func TestRemoveOldLaunchFilesKeepsLinks(t *testing.T) {
	now := cleanupNow()
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "learn-target.command")
	writeLaunchFile(t, target, now.Add(-2*time.Hour))
	link := filepath.Join(dir, "learn-1.command")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	old := filepath.Join(dir, "learn-2.command")
	writeLaunchFile(t, old, now.Add(-2*time.Hour))

	removeOldLaunchFiles(dir, now)

	assertKept(t, link)
	assertKept(t, target)
	assertRemoved(t, old)
}

// A directory that is not there is no error, and is not made.
func TestRemoveOldLaunchFilesWithoutADirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent-launch")
	removeOldLaunchFiles(dir, cleanupNow())
	assertRemoved(t, dir)
}
