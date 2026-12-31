package guest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

const (
	postgresFlags      = mountFlags | syscall.MS_NOEXEC
	postgresBaseMiB    = 96
	postgresScratchMiB = 160
	sealedPostgres     = postgresFlags | syscall.MS_RDONLY
)

// OpenPostgresBase keeps the verified files on a read-only guest mount.
// Call only from PID 1's event loop after making the mount tree private.
// Release after closing all readers. Retry a busy release before reuse.
// An error during setup or cleanup must stop the disposable boot.
func OpenPostgresBase(ctx context.Context, blobs fs.FS) (path string, release func() error, err error) {
	return openPostgresMount(ctx, blobs, postgresDataOnly)
}

func openPostgresMount(ctx context.Context, blobs fs.FS, profile postgresFileProfile) (path string, release func() error, err error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	if blobs == nil {
		return "", nil, syscall.EINVAL
	}
	if os.Getpid() != 1 {
		return "", nil, syscall.EPERM
	}
	var base, scratch postgresMount
	defer func() {
		err = errors.Join(err, ctx.Err())
		if err != nil {
			path, release = "", nil
			err = errors.Join(err, scratch.close(), base.close())
		}
	}()
	if err := base.open("/postgres-base", fmt.Sprintf("size=%dm,nr_inodes=1200", postgresBaseMiB)); err != nil {
		return "", nil, err
	}
	// The cache and inspection copy coexist during the layer visit.
	if err := scratch.open("/postgres-scratch", fmt.Sprintf("size=%dm,nr_inodes=1200", postgresScratchMiB)); err != nil {
		return "", nil, err
	}
	path, err = StagePostgresBase(ctx, blobs, scratch.path, base.path)
	if err != nil {
		return "", nil, err
	}
	if err := scratch.close(); err != nil {
		return "", nil, err
	}
	if err := preparePostgresRuntime(path, profile); err != nil {
		return "", nil, err
	}
	if err := syscall.Mount("", base.path, "", syscall.MS_REMOUNT|sealedPostgres, ""); err != nil {
		return "", nil, err
	}
	if err := checkPostgresMount(path); err != nil {
		return "", nil, err
	}
	return path, base.close, nil
}

func checkPostgresMount(path string) error {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return err
	}
	if st.Flags&sealedPostgres != sealedPostgres {
		return errors.New("missing PostgreSQL mount restrictions")
	}
	return nil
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
