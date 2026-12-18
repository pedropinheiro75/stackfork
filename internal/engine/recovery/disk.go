//go:build linux || darwin

package recovery

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Disk identifies the bytes of a detached filesystem image. Keep the
// trusted value separately from the copy being restored.
type Disk struct {
	Size   int64
	SHA256 [32]byte
}

// InspectDisk hashes a private disk after the guest has unmounted it and
// the launcher has exited. The caller must exclude writers throughout
// inspection and backup. An advisory file lock cannot stop a running VM.
func InspectDisk(ctx context.Context, path string) (Disk, error) {
	return readDisk(ctx, path, 0, io.Discard)
}

func readDisk(ctx context.Context, path string, size int64, dst io.Writer) (Disk, error) {
	if err := ctx.Err(); err != nil {
		return Disk{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return Disk{}, err
	}
	if !info.Mode().IsRegular() || !private(info, 0600) || info.Size() <= 0 || size != 0 && info.Size() != size {
		return Disk{}, ErrInvalid
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Disk{}, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return Disk{}, err
	}
	if !os.SameFile(info, opened) || opened.Size() != info.Size() {
		return Disk{}, ErrInvalid
	}
	h := sha256.New()
	writer := io.MultiWriter(dst, h)
	buf := make([]byte, 128<<10)
	for left := info.Size(); left > 0; {
		if err := ctx.Err(); err != nil {
			return Disk{}, err
		}
		n, err := io.ReadFull(f, buf[:min(left, int64(len(buf)))])
		if err != nil {
			return Disk{}, err
		}
		if _, err := writer.Write(buf[:n]); err != nil {
			return Disk{}, err
		}
		left -= int64(n)
	}
	if n, err := f.Read(buf[:1]); n != 0 || err != io.EOF {
		return Disk{}, errors.Join(ErrInvalid, err)
	}
	if err := ctx.Err(); err != nil {
		return Disk{}, err
	}
	return Disk{Size: info.Size(), SHA256: [32]byte(h.Sum(nil))}, nil
}

// CopyDisk creates a backup or restores a backup to a fresh name. Both
// directories must remain private and stable for the duration of the call.
// After any error, never boot a destination without verifying it again.
func CopyDisk(ctx context.Context, src, dst string, expected Disk) (err error) {
	if expected.Size <= 0 || expected.SHA256 == [32]byte{} {
		return ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	parent := filepath.Dir(dst)
	info, err := os.Lstat(parent)
	if err != nil {
		return err
	}
	if !info.IsDir() || !private(info, 0700) {
		return ErrInvalid
	}
	dir, err := os.Open(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	if _, err := os.Lstat(dst); err == nil {
		return os.ErrExist
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.CreateTemp(parent, ".disk-")
	if err != nil {
		return err
	}
	defer func() {
		// Only the staging name belongs to this invocation. Even if
		// directory sync fails, never unlink a published destination.
		err = errors.Join(err, os.Remove(f.Name()), dir.Sync())
	}()
	got, err := readDisk(ctx, src, expected.Size, f)
	if err == nil && got != expected {
		err = ErrInvalid
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Link is atomic and fails if another caller won the name.
	return os.Link(f.Name(), dst)
}
