package state

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// Two prepares at the same time never get one address: the second sees the claim of the
// first, although no manifest has the address yet.
func TestTwoPreparesNeverClaimOneHostname(t *testing.T) {
	eachBase(t, twoPreparesNeverClaimOneHostname)
}

func twoPreparesNeverClaimOneHostname(t *testing.T, base, neighbour string) {
	claimAt(t, neighbour, "sf-decoy", "x")
	projects := []string{"sf-a", "sf-b", "sf-c", "sf-d", "sf-e", "sf-f", "sf-g", "sf-h"}
	var wg, choosing sync.WaitGroup
	choosing.Add(len(projects)) // all of them before the first starts, or it could wait for nobody
	got := make(chan string, len(projects))
	for _, p := range projects {
		wg.Add(1)
		go func() {
			defer wg.Done()
			chosen := sync.OnceFunc(choosing.Done)
			defer chosen()
			dir := filepath.Join(base, p)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Error(err)
				return
			}
			lock, err := AcquireLock(filepath.Join(dir, ".lock"))
			if err != nil {
				t.Error(err)
				return
			}
			defer lock.Release()
			name, release, err := ClaimHostname(base, dir, func() (string, error) {
				for _, n := range []string{"x", "y", "x-" + p} {
					if !ClaimedHostname(base, "sf", p, n) {
						time.Sleep(2 * time.Millisecond) // somebody could come in between here
						return n, nil
					}
				}
				return "", nil
			})
			if err != nil {
				t.Error(err)
				return
			}
			got <- name
			chosen()
			choosing.Wait() // the Compose files are read, while the others choose
			release()
		}()
	}
	wg.Wait()
	close(got)
	seen := map[string]bool{}
	for n := range got {
		if n == "" || seen[n] {
			t.Errorf("%q twice", n)
		}
		seen[n] = true
	}
	if !seen["x"] {
		t.Errorf("only the neighbour claims x, so it is free here: %v", seen)
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if _, err := os.Stat(filepath.Join(base, e.Name(), hostnameClaim)); err == nil {
			t.Errorf("the claim of %s stays", e.Name())
		}
	}
}

// A claim is about others, and only while the prepare that made it lives.
func TestAClaimEndsWithItsPrepare(t *testing.T) {
	eachBase(t, aClaimEndsWithItsPrepare)
}

func aClaimEndsWithItsPrepare(t *testing.T, base, neighbour string) {
	claimAt(t, neighbour, "sf-decoy", "x.localhost")
	dir := filepath.Join(base, "sf-a")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireLock(filepath.Join(dir, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	_, release, err := ClaimHostname(base, dir, func() (string, error) { return "x.localhost", nil })
	if err != nil {
		t.Fatal(err)
	}
	claimed := func(project, name string) bool { return ClaimedHostname(base, "sf", project, name) }
	if !claimed("sf-b", "x.localhost") || claimed("sf-a", "x.localhost") || claimed("sf-b", "y.localhost") || ClaimedHostname(base, "idv", "sf-b", "x.localhost") {
		t.Error("it counts for others, and for its name")
	}
	lock.Release() //nolint:errcheck // as when its process dies
	if claimed("sf-b", "x.localhost") {
		t.Error("nobody holds it any more")
	}
	lock, err = AcquireLock(filepath.Join(dir, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	release()
	if claimed("sf-b", "x.localhost") {
		t.Error("the manifest has it by now")
	}
	if _, _, err := ClaimHostname(base, dir, func() (string, error) { return "", os.ErrInvalid }); err != os.ErrInvalid || claimed("sf-b", "") {
		t.Errorf("a choice that failed claims nothing: %v", err)
	}
}

// claimAt claims name for project, as a prepare that goes on until the test ends. The
// function that it returns ends the prepare as a crash does: the claim stays, unlocked.
func claimAt(t *testing.T, base, project, name string) (die func()) {
	t.Helper()
	dir := filepath.Join(base, project)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireLock(filepath.Join(dir, ".lock"))
	if err != nil {
		t.Fatal(err)
	}
	die = sync.OnceFunc(func() { lock.Release() }) //nolint:errcheck // as when its process dies
	t.Cleanup(die)
	if _, _, err := ClaimHostname(base, dir, func() (string, error) { return name, nil }); err != nil {
		t.Fatal(err)
	}
	return die
}

// The current and the legacy environments, each with a claim that lives and one whose
// prepare died.
func TestClaimsReadTheStateDirectoryLiterally(t *testing.T) {
	eachBase(t, func(t *testing.T, base, neighbour string) {
		for _, prefix := range []string{"sf", "idv"} {
			claimAt(t, base, prefix+"-live", prefix+"-live.localhost")
			claimAt(t, base, prefix+"-dead", prefix+"-dead.localhost")()
			claimAt(t, neighbour, prefix+"-decoy", prefix+"-decoy.localhost")
		}
		for _, prefix := range []string{"sf", "idv"} {
			if _, err := os.Stat(filepath.Join(base, prefix+"-dead", hostnameClaim)); err != nil {
				t.Fatalf("the stale claim is not there to be ignored: %v", err)
			}
			for name, want := range map[string]bool{"live": true, "dead": false, "decoy": false} {
				if got := ClaimedHostname(base, prefix, prefix+"-me", prefix+"-"+name+".localhost"); got != want {
					t.Errorf("%s-%s: claimed %v, want %v", prefix, name, got, want)
				}
			}
			if !ClaimedHostname(neighbour, prefix, prefix+"-me", prefix+"-decoy.localhost") {
				t.Errorf("%s: the neighbour has no active claim to be ignored", prefix)
			}
		}
	})
}
