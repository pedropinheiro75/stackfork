package guest

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// Keep the workload mount distinct from the data-only reader. The owner
// must reserve the same staging budget and release only after shutdown.
type postgresRuntime struct {
	base postgresBase
}

func openPostgresRuntime(ctx context.Context, blobs fs.FS) (*postgresRuntime, error) {
	path, release, err := openPostgresMount(ctx, blobs, postgresSetupFiles)
	if err != nil {
		return nil, err
	}
	return &postgresRuntime{base: postgresBase{path, release}}, nil
}

// Decide whether this job gets the package tree and which subtrees, if
// any, can contain code. A session probe shares the database inventory
// but never needs executable mappings. The app gets no package mounts.
func (s *Supervisor) postgresMounts(mode string) (bind bool, executable []string) {
	switch {
	case s.postgres == nil || mode == counterApp:
		return false, nil
	case mode == counterDB && s.counterFiles():
		// The session inventory excludes the shell and initializer.
		return true, []string{"lib", "usr/lib"}
	case s.jobOnly && mode == s.program && (mode == postgresVersion || mode == postgresInit):
		return true, postgresCodeDirs[:]
	default:
		return true, nil
	}
}

// Call only on the locked fork thread after privateMounts. The target
// is a fresh job root. On failure, retire the thread without forking.
func (r *postgresRuntime) bind(target string, executable []string) error {
	if os.Getpid() != 1 || syscall.Gettid() == 1 {
		return syscall.EPERM
	}
	thread, err := os.Readlink("/proc/thread-self/ns/mnt")
	if err != nil {
		return err
	}
	leader, err := os.Readlink("/proc/1/ns/mnt")
	if err != nil {
		return err
	}
	if thread == leader {
		return syscall.EPERM
	}
	if err := r.base.bind(target); err != nil {
		return err
	}
	// Keep /usr/share on the original noexec bind. Only the subtree
	// containing the programs and PostgreSQL modules needs a new mount.
	if err := syscall.Mount(r.base.path+"/usr/lib", target+"/usr/lib", "", syscall.MS_BIND, ""); err != nil {
		return err
	}
	for _, dir := range executable {
		path := target + "/" + dir
		const flags = mountFlags | syscall.MS_RDONLY
		if err := syscall.Mount("", path, "", syscall.MS_BIND|syscall.MS_REMOUNT|flags, ""); err != nil {
			return err
		}
		var st syscall.Statfs_t
		if err := syscall.Statfs(path, &st); err != nil {
			return err
		}
		if st.Flags&sealedPostgres != flags {
			return errors.New("unexpected PostgreSQL runtime mount flags")
		}
	}
	return nil
}
