//go:build !windows

package state

import (
	"errors"
	"os"
	"syscall"
)

// ErrLocked is what TryLock returns when another holder has the lock.
var ErrLocked = errors.New("lock is held")

// TryLock takes the exclusive lock without waiting (LOCK_EX|LOCK_NB). It
// returns ErrLocked when someone else holds it.
func TryLock(path string) (*Lock, error) {
	return tryLock(path, os.O_WRONLY|os.O_APPEND, syscall.LOCK_EX)
}

// TrySharedLock permits other shared holders and never waits for an exclusive one.
func TrySharedLock(path string) (*Lock, error) {
	return tryLock(path, os.O_RDWR, syscall.LOCK_SH)
}

func tryLock(path string, mode, how int) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|mode, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	if !isAt(f, path) { // its holder took the file away a moment ago
		f.Close()
		return nil, ErrLocked
	}
	return &Lock{file: f}, nil
}

// isAt says that f is still the file at path. The removal of an instance takes the files of
// its locks away while it holds them, and a lock on such a file keeps nobody out.
func isAt(f *os.File, path string) bool {
	mine, err := f.Stat()
	if err != nil {
		return false
	}
	there, err := os.Stat(path)
	return err == nil && os.SameFile(mine, there)
}

// Held reports whether another holder has an exclusive lock on path right
// now. It tries a shared, non-blocking lock and drops it at once. A missing
// file or any error reads as not held.
func Held(path string) bool {
	held, _ := CheckHeld(path)
	return held
}

// CheckHeld reports an exclusive holder, distinguishing an unlocked
// file from a failed check. A missing file has no holder.
func CheckHeld(path string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return true, nil
		}
		return false, err
	}
	syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false, nil
}

// Lock holds a shared or exclusive flock.
type Lock struct {
	file *os.File
}

// AcquireLock mirrors Python's `with (state / '.lock').open('a') as lock:
// fcntl.flock(lock, fcntl.LOCK_EX)`. Blocks until the lock is available.
func AcquireLock(path string) (*Lock, error) {
	for {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			f.Close()
			return nil, err
		}
		if isAt(f, path) {
			return &Lock{file: f}, nil
		}
		f.Close() // the one before took the file away: lock the one that is there now
	}
}

// Release unlocks and closes the lock file.
func (l *Lock) Release() error {
	unlockErr := syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	closeErr := l.file.Close()
	if unlockErr != nil {
		return unlockErr
	}
	return closeErr
}
