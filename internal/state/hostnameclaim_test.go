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
	base := t.TempDir()
	var wg sync.WaitGroup
	got := make(chan string, 8)
	for _, p := range []string{"sf-a", "sf-b", "sf-c", "sf-d", "sf-e", "sf-f", "sf-g", "sf-h"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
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
			time.Sleep(50 * time.Millisecond) // the Compose files are read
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
}

// A claim is about others, and only while the prepare that made it lives.
func TestAClaimEndsWithItsPrepare(t *testing.T) {
	base := t.TempDir()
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
