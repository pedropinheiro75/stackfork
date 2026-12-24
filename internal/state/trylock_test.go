package state

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestTryLockAndHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".run.lock")
	if Held(path) {
		t.Fatal("Held on a missing file must be false")
	}
	l, err := TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := TryLock(path); !errors.Is(err, ErrLocked) {
		t.Fatalf("second TryLock = %v, want ErrLocked", err)
	}
	if !Held(path) {
		t.Fatal("Held must be true while held")
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if Held(path) {
		t.Fatal("Held must be false after release")
	}
	l2, err := TryLock(path)
	if err != nil {
		t.Fatalf("TryLock after release: %v", err)
	}
	l2.Release()
}

func TestTryLockShared(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".clone.lock")
	if held, err := CheckHeld(path); err != nil || held {
		t.Fatalf("missing lock: %v, %v", held, err)
	}
	if _, err := CheckHeld(path + "\x00"); err == nil {
		t.Fatal("lost lock check error")
	}
	a, err := TrySharedLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	b, err := TrySharedLock(path)
	if err != nil {
		t.Fatal(err)
	}
	b.Release()
	if held, err := CheckHeld(path); err != nil || held {
		t.Fatalf("shared lock reported as exclusive: %v, %v", held, err)
	}
	if l, err := TryLock(path); !errors.Is(err, ErrLocked) {
		if l != nil {
			l.Release()
		}
		t.Fatalf("expected exclusive lock to conflict: %v", err)
	}
}
