//go:build !windows

package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The removal of an instance takes the files of its locks away while it holds them. Who
// waited for such a lock must get the one that is there by then: the old file keeps nobody
// out.
func TestALockIsOnTheFileThatIsThere(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".lock")
	first, err := AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	waits := make(chan *Lock)
	go func() {
		l, err := AcquireLock(path)
		if err != nil {
			t.Error(err)
		}
		waits <- l
	}()
	time.Sleep(100 * time.Millisecond) // it has the old file open
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	first.Release()
	second := <-waits
	if !Held(path) {
		t.Error("nobody else sees the second lock")
	}
	if _, err := TryLock(path); !errors.Is(err, ErrLocked) {
		t.Errorf("a third one got in: %v", err)
	}
	second.Release()

	// a try finds the file, and the file goes before the lock is on it
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !isAt(f, path) {
		t.Error("it is there")
	}
	os.Remove(path)
	if isAt(f, path) {
		t.Error("it is gone")
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if isAt(f, path) {
		t.Error("another one is there")
	}
}
