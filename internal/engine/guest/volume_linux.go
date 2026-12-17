package guest

import (
	"fmt"
	"os"
	"syscall"
)

// Volume selects a fixed directory on the disposable guest disk.
// The owner IDs are outside the supervisor's transient identity pool.
type Volume uint8

const (
	NoVolume Volume = iota
	VolumeA
	VolumeB
)

func (v Volume) location() (string, uint32, error) {
	switch v {
	case VolumeA:
		return "/volumes/a", 2_000_001, nil
	case VolumeB:
		return "/volumes/b", 2_000_002, nil
	default:
		return "", 0, syscall.EINVAL
	}
}

// Create is only for the first boot of a freshly formatted disk.
func (v Volume) Create() error {
	dir, uid, err := v.location()
	if err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	return os.Chown(dir, int(uid), int(uid))
}

func (r *jobRoot) attach(v Volume) (uint32, error) {
	dir, uid, err := v.location()
	if err != nil {
		return 0, err
	}
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return 0, err
	}
	// Keep the same directory open from validation until unmount. The
	// supervisor owns the descriptor even on a partially failed launch.
	r.lease = os.NewFile(uintptr(fd), dir)
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return 0, err
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return 0, err
	}
	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(fd, &fs); err != nil {
		return 0, err
	}
	const ext4Magic = 0xef53
	if fs.Type != ext4Magic || st.Uid != uid || st.Gid != uid || st.Mode&07777 != 0700 {
		return 0, fmt.Errorf("unexpected volume metadata for %s", dir)
	}
	target := r.path() + "/data"
	if err := os.Mkdir(target, 0755); err != nil {
		return 0, err
	}
	if err := syscall.Mount(fmt.Sprintf("/proc/self/fd/%d", fd), target, "", syscall.MS_BIND, ""); err != nil {
		return 0, err
	}
	r.attached = true
	const flags = syscall.MS_BIND | syscall.MS_REMOUNT | mountFlags | syscall.MS_NOEXEC
	return uid, syscall.Mount("", target, "", flags, "")
}
