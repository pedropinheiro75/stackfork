package guest

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"syscall"
)

const postgresFlags = mountFlags | syscall.MS_NOEXEC

// OpenPostgresBase keeps the verified files on a read-only guest mount.
// Call only from PID 1's event loop after making the mount tree private.
// Release after closing all readers. Retry a busy release before reuse.
// An error during setup or cleanup must stop the disposable boot.
func OpenPostgresBase(ctx context.Context, blobs fs.FS) (root string, release func() error, err error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if os.Getpid() != 1 {
		return "", nil, syscall.EPERM
	}
	var base, scratch postgresMount
	defer func() {
		err = errors.Join(err, ctx.Err())
		if err != nil {
			root, release = "", nil
			err = errors.Join(err, scratch.close(), base.close())
		}
	}()
	if err := base.open("/postgres-base", "size=96m,nr_inodes=1200"); err != nil {
		return "", nil, err
	}
	// The cache and inspection copy coexist during the layer visit.
	if err := scratch.open("/postgres-scratch", "size=160m,nr_inodes=1200"); err != nil {
		return "", nil, err
	}
	root, err = StagePostgresBase(ctx, blobs, scratch.path, base.path)
	if err != nil {
		return "", nil, err
	}
	if err := scratch.close(); err != nil {
		return "", nil, err
	}
	const sealed = postgresFlags | syscall.MS_RDONLY
	if err := syscall.Mount("", base.path, "", syscall.MS_REMOUNT|sealed, ""); err != nil {
		return "", nil, err
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(root, &st); err != nil {
		return "", nil, err
	}
	if st.Flags&sealed != sealed {
		return "", nil, errors.New("missing PostgreSQL mount restrictions")
	}
	return root, base.close, nil
}

type postgresMount struct {
	path    string
	mounted bool
}

func (m *postgresMount) open(path, limits string) error {
	if err := os.Mkdir(path, 0700); err != nil {
		return err
	}
	m.path = path
	if err := syscall.Mount("tmpfs", path, "tmpfs", postgresFlags, "mode=700,"+limits); err != nil {
		return err
	}
	m.mounted = true
	return nil
}

// Keep progress if either operation fails. Never remove a mounted tree.
func (m *postgresMount) close() error {
	if m.path == "" {
		return nil
	}
	if m.mounted {
		if err := syscall.Unmount(m.path, 0); err != nil {
			return err
		}
		m.mounted = false
	}
	if err := syscall.Rmdir(m.path); err != nil {
		return err
	}
	m.path = ""
	return nil
}
