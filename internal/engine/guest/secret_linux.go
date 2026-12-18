package guest

import (
	"errors"
	"os"
	"syscall"
)

// StartWithSecret consumes and clears a disposable buffer for a single
// diskless job. The caller owns authorization and must not retain copies.
// This fixture accepts one fixed file and no caller-selected paths.
func (s *Supervisor) StartWithSecret(mode string, budget Budget, ready *os.File, value []byte) (*Child, error) {
	defer clear(value)
	if len(value) == 0 || len(value) > 4096 {
		return nil, syscall.EINVAL
	}
	return s.start(mode, budget, ready, NoVolume, value)
}

type secretMount struct {
	source, target string
}

// The supervisor keeps a writable view outside the job root so it can
// unlink the file after the cgroup empties, even if a peer namespace
// still has an inaccessible copy of the mount.
func (r *jobRoot) installSecret(uid uint32, value []byte) error {
	source := r.dir + "/private"
	target := r.path() + "/run/secrets"
	if err := os.Mkdir(source, 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(target, 0755); err != nil {
		return err
	}
	const flags = mountFlags | syscall.MS_NOEXEC
	if err := syscall.Mount("tmpfs", source, "tmpfs", flags, "size=4096,nr_inodes=2,noswap,mode=711"); err != nil {
		return err
	}
	r.secret.source = source
	path := source + "/sample"
	if err := os.WriteFile(path, value, 0400); err != nil {
		return err
	}
	if err := os.Chown(path, int(uid), int(uid)); err != nil {
		return err
	}
	if err := syscall.Mount(source, target, "", syscall.MS_BIND, ""); err != nil {
		return err
	}
	r.secret.target = target
	return syscall.Mount("", target, "", syscall.MS_REMOUNT|syscall.MS_BIND|syscall.MS_RDONLY|flags, "")
}

func (m *secretMount) close() error {
	if m.target != "" {
		if err := syscall.Unmount(m.target, 0); err != nil {
			return err
		}
		m.target = ""
	}
	if m.source != "" {
		if err := os.Remove(m.source + "/sample"); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err := syscall.Unmount(m.source, 0); err != nil {
			return err
		}
		m.source = ""
	}
	return nil
}
