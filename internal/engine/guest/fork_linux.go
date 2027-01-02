package guest

import (
	"errors"
	"os"
	"runtime"
	"strings"
	"syscall"
)

// The event loop waits through ForkExec, so the peer list and the
// supervisor's mounts stay fixed until the child has its own namespace.
func (s *Supervisor) forkJob(argv []string, uid uint32, attr *syscall.ProcAttr) (int, error) {
	mode := argv[2]
	type result struct {
		pid int
		err error
	}
	done := make(chan result)
	go func() {
		// Exit locked so the runtime retires this thread and its mount
		// namespace. The original thread stays with the guest leader.
		runtime.LockOSThread()
		if err := s.privateMounts(attr.Sys.Chroot); err != nil {
			done <- result{err: err}
			return
		}
		if s.needsNull(mode) {
			if err := mountNull(attr.Sys.Chroot); err != nil {
				done <- result{err: err}
				return
			}
		}
		if mode == "pg-session" || mode == counterDB {
			dir := attr.Sys.Chroot + "/run/pgtrial"
			if err := syscall.Mount("tmpfs", dir, "tmpfs", mountFlags|syscall.MS_NOEXEC, "mode=700,size=16k,nr_inodes=8,noswap"); err != nil {
				done <- result{err: err}
				return
			}
			if err := os.Chown(dir, int(uid), int(uid)); err != nil {
				done <- result{err: err}
				return
			}
		}
		if s.postgres != nil && mode != counterApp {
			bind := s.postgres.bind
			if s.jobOnly && mode == s.program && (mode == postgresVersion || mode == postgresInit) {
				tree := postgresRuntime{base: *s.postgres}
				bind = tree.bind
			}
			if err := bind(attr.Sys.Chroot); err != nil {
				done <- result{err: err}
				return
			}
		}
		pid, err := syscall.ForkExec("/init", argv, attr)
		done <- result{pid, err}
	}()
	r := <-done
	return r.pid, r.err
}

// Only the private fork namespace sees this mount. It disappears with
// the namespace even if setup or ForkExec fails partway through.
func mountNull(root string) error {
	dir := root + "/dev"
	const flags = syscall.MS_NOSUID | syscall.MS_NOEXEC
	if err := syscall.Mount("tmpfs", dir, "tmpfs", flags, "mode=755,size=4k,nr_inodes=2"); err != nil {
		return err
	}
	if err := syscall.Mknod(dir+"/null", syscall.S_IFCHR|0666, 0x103); err != nil {
		return err
	}
	if err := os.Chmod(dir+"/null", 0666); err != nil {
		return err
	}
	return syscall.Mount("", dir, "", syscall.MS_REMOUNT|syscall.MS_RDONLY|flags, "")
}

func (s *Supervisor) privateMounts(rootPath string) error {
	if syscall.Gettid() == 1 {
		return errors.New("cannot isolate mounts on the guest leader")
	}
	if err := syscall.Unshare(syscall.CLONE_NEWNS); err != nil {
		return err
	}
	// prepareBase made the entire tree private before the first job.
	// Check the namespace before detaching anything from this copy.
	const self = "/proc/thread-self"
	ns, err := os.Readlink(self + "/ns/mnt")
	if err != nil {
		return err
	}
	leader, err := os.Readlink("/proc/1/ns/mnt")
	if err != nil {
		return err
	}
	if ns == leader {
		return errors.New("shared supervisor mount namespace")
	}
	for _, peer := range s.children {
		if err := syscall.Unmount(peer.fs.dir, syscall.MNT_DETACH); err != nil {
			return err
		}
	}

	// Inspect the full tree before chroot hides the other mount points.
	// All job paths are generated here and contain no escaped characters.
	data, err := os.ReadFile(self + "/mountinfo")
	if err != nil {
		return err
	}
	found := false
	dir := strings.TrimSuffix(rootPath, "/root")
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) < 6 {
			return errors.New("invalid guest mount table")
		}
		path := fields[4]
		if strings.HasPrefix(path, jobs+"/") && path != dir && !strings.HasPrefix(path, dir+"/") {
			return syscall.EBUSY
		}
		if path == rootPath {
			found = true
		}
	}
	if !found {
		return errors.New("missing job root mount")
	}
	return nil
}
