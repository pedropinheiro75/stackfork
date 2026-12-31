package guest

import (
	"context"
	"errors"
	"io/fs"
	"os/signal"
	"syscall"
)

const postgresVersion = "postgres:version"

type postgresBase struct {
	path    string
	release func() error
}

// NewPostgresSupervisor reserves a fresh boot for one diskless "postgres"
// fixture. Only the built-in reader runs. Discard the boot on setup failure.
func NewPostgresSupervisor(ctx context.Context, blobs fs.FS) (*Supervisor, error) {
	return newPostgresSupervisor(ctx, blobs, false)
}

// NewPostgresVersionSupervisor allows RunJob to ask the pinned server
// for its version once. The boot has no database volume or network.
func NewPostgresVersionSupervisor(ctx context.Context, blobs fs.FS) (*Supervisor, error) {
	return newPostgresSupervisor(ctx, blobs, true)
}

func newPostgresSupervisor(ctx context.Context, blobs fs.FS, version bool) (*Supervisor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if blobs == nil {
		return nil, syscall.EINVAL
	}
	s, err := newSupervisor([]byte("postgres"), Application{}, StatusImage{}, JobImage{})
	if err != nil {
		return nil, err
	}
	// Keep the whole staging allowance off the job budget even after
	// inspection ends. The boot can still hold the original layer in RAM.
	const reserved = (postgresBaseMiB + postgresScratchMiB) << 20
	if s.free.Memory < reserved {
		signal.Stop(s.changed)
		return nil, errors.New("insufficient memory for PostgreSQL files")
	}
	s.free.Memory -= reserved
	if version {
		tree, err := openPostgresRuntime(ctx, blobs)
		if err != nil {
			signal.Stop(s.changed)
			return nil, err
		}
		s.postgres = &tree.base
		s.jobOnly, s.program = true, postgresVersion
		return s, nil
	}
	path, release, err := OpenPostgresBase(ctx, blobs)
	if err != nil {
		signal.Stop(s.changed)
		return nil, err
	}
	s.postgres = &postgresBase{path, release}
	return s, nil
}

var postgresDirs = [...]string{"/bin", "/etc", "/lib", "/usr"}

// Bind only on the locked fork thread after it leaves the supervisor's
// mount namespace. Even a partial set disappears with that namespace.
func (b *postgresBase) bind(target string) error {
	for _, dir := range postgresDirs {
		if err := syscall.Mount(b.path+dir, target+dir, "", syscall.MS_BIND, ""); err != nil {
			return err
		}
		if err := checkPostgresMount(target + dir); err != nil {
			return err
		}
	}
	return nil
}
