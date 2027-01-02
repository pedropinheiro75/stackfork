package guest

import (
	"errors"
	"os"
	"syscall"
)

const (
	apiBase    = "/fixture-api"
	statusBase = "/fixture-status"
	jobBase    = "/fixture-job"
	lower      = "/fixture-base"
	jobs       = "/fixture-jobs"
	mountFlags = syscall.MS_NOSUID | syscall.MS_NODEV
)

// Create a separate immutable base for the selected program. No archive
// path, mode or host mount enters a base.
func prepareBase(sample []byte, app Application, status StatusImage, job JobImage) error {
	if err := syscall.Mount("", "/", "", syscall.MS_PRIVATE|syscall.MS_REC, ""); err != nil {
		return err
	}
	if err := os.Mkdir(jobs, 0700); err != nil {
		return err
	}
	init, err := os.ReadFile("/init")
	if err != nil {
		return err
	}
	if err := base(lower, init, func() error {
		// Writable to each fixture through copy-up only.
		if err := os.WriteFile(lower+"/sample", sample, 0600); err != nil {
			return err
		}
		return os.Chmod(lower+"/sample", 0666)
	}); err != nil {
		return err
	}
	if job.program != nil {
		return base(jobBase, init, func() error {
			return os.WriteFile(jobBase+"/"+job.name, job.program, 0555)
		})
	}
	if status.program != nil {
		return base(statusBase, init, func() error {
			if err := os.WriteFile(statusBase+"/status", status.program, 0555); err != nil {
				return err
			}
			return os.WriteFile(statusBase+"/label", []byte("status"), 0444)
		})
	}
	if app.program == nil {
		return nil
	}
	return base(apiBase, init, func() error {
		if err := os.WriteFile(apiBase+"/api", app.program, 0555); err != nil {
			return err
		}
		return os.WriteFile(apiBase+"/label", app.label, 0444)
	})
}

func base(path string, init []byte, populate func() error) error {
	if err := os.Mkdir(path, 0755); err != nil {
		return err
	}
	if err := syscall.Mount("tmpfs", path, "tmpfs", mountFlags, "size=16m,mode=755"); err != nil {
		return err
	}
	if err := os.WriteFile(path+"/init", init, 0555); err != nil {
		return err
	}
	if err := populate(); err != nil {
		return err
	}
	return syscall.Mount("", path, "", syscall.MS_REMOUNT|syscall.MS_RDONLY|mountFlags, "")
}

type jobRoot struct {
	secret          secretMount
	dir             string
	lease           *os.File
	attached        bool
	scratch, merged bool
}

func (r *jobRoot) path() string { return r.dir + "/root" }

// mount uses the named program base read-only. An empty name selects the
// shared base with a private writable layer.
func (r *jobRoot) mount(program, mode string, data, privateNull bool) error {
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
	// Prepare the mount point before making the program overlay read-only.
	// The immutable base is shared with diskless jobs, so keep it untouched.
	if mode == "pg-session" || mode == counterDB {
		if err := os.MkdirAll(dir+"/upper/run/pgtrial", 0755); err != nil {
			return err
		}
	}
	if privateNull {
		if err := os.Mkdir(dir+"/upper/dev", 0755); err != nil {
			return err
		}
	}
	if data {
		if err := os.Mkdir(dir+"/upper/data", 0755); err != nil {
			return err
		}
	}
	if program == lower {
		for _, dir := range postgresDirs {
			if err := os.Mkdir(r.dir+"/upper"+dir, 0755); err != nil {
				return err
			}
		}
	}
	source, flags := lower, uintptr(mountFlags)
	if program != "" {
		source, flags = program, flags|syscall.MS_RDONLY
	}
	opts := "lowerdir=" + source + ",upperdir=" + dir + "/upper,workdir=" + dir + "/work"
	if err := syscall.Mount("overlay", r.path(), "overlay", flags, opts); err != nil {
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
