package guest

import (
	"errors"
	"os"
	"syscall"
)

const (
	lower      = "/fixture-base"
	jobs       = "/fixture-jobs"
	mountFlags = syscall.MS_NOSUID | syscall.MS_NODEV
)

// The VM owns this synthetic base for one boot. Only the built-in init
// binary can run. No archive paths, modes or host mounts enter the base.
func prepareBase(sample []byte) error {
	if err := syscall.Mount("", "/", "", syscall.MS_PRIVATE|syscall.MS_REC, ""); err != nil {
		return err
	}
	if err := os.Mkdir(jobs, 0700); err != nil {
		return err
	}
	if err := os.Mkdir(lower, 0755); err != nil {
		return err
	}
	if err := syscall.Mount("tmpfs", lower, "tmpfs", mountFlags, "size=16m,mode=755"); err != nil {
		return err
	}
	init, err := os.ReadFile("/init")
	if err != nil {
		return err
	}
	if err := os.WriteFile(lower+"/init", init, 0555); err != nil {
		return err
	}
	if err := os.WriteFile(lower+"/sample", sample, 0600); err != nil {
		return err
	}
	// Writable to each fixture through copy-up only.
	if err := os.Chmod(lower+"/sample", 0666); err != nil {
		return err
	}
	return syscall.Mount("", lower, "", syscall.MS_REMOUNT|syscall.MS_RDONLY|mountFlags, "")
}

type jobRoot struct {
	secret          secretMount
	dir             string
	lease           *os.File
	attached        bool
	scratch, merged bool
}

func (r *jobRoot) path() string { return r.dir + "/root" }

func (r *jobRoot) mount() error {
	dir, err := os.MkdirTemp(jobs, "job-")
	if err != nil {
		return err
	}
	r.dir = dir
	if err := syscall.Mount("tmpfs", dir, "tmpfs", mountFlags, "size=8m,nr_inodes=1024,mode=700"); err != nil {
		return err
	}
	r.scratch = true
	for _, name := range []string{"upper", "work", "root"} {
		if err := os.Mkdir(dir+"/"+name, 0755); err != nil {
			return err
		}
	}
	opts := "lowerdir=" + lower + ",upperdir=" + dir + "/upper,workdir=" + dir + "/work"
	if err := syscall.Mount("overlay", r.path(), "overlay", mountFlags, opts); err != nil {
		return err
	}
	r.merged = true
	return nil
}

// Retain progress across retries. Never recursively delete a mount point.
func (r *jobRoot) close() error {
	if r.dir == "" {
		return nil
	}
	if err := r.secret.close(); err != nil {
		return err
	}
	if r.attached {
		if err := syscall.Unmount(r.path()+"/data", 0); err != nil {
			return err
		}
		r.attached = false
	}
	if r.lease != nil {
		err := r.lease.Close()
		r.lease = nil
		if err != nil {
			return err
		}
	}
	if r.merged {
		if err := syscall.Unmount(r.path(), 0); err != nil {
			return err
		}
		r.merged = false
	}
	if r.scratch {
		if err := syscall.Unmount(r.dir, 0); err != nil {
			return err
		}
		r.scratch = false
	}
	if err := os.Remove(r.dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	r.dir = ""
	return nil
}
