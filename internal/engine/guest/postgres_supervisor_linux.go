package guest

import (
	"context"
	"errors"
	"io/fs"
	"os/signal"
	"syscall"
)

const postgresVersion = "postgres:version"
const postgresInit = "postgres:initdb"

type postgresBase struct {
	path    string
	release func() error
}

// NewPostgresSupervisor reserves a fresh boot for one diskless "postgres"
// fixture. Only the built-in reader runs. Discard the boot on setup failure.
func NewPostgresSupervisor(ctx context.Context, blobs fs.FS) (*Supervisor, error) {
	return newPostgresSupervisor(ctx, blobs, "")
}

// NewPostgresVersionSupervisor allows RunJob to ask the pinned server
// for its version once. The boot has no database volume or network.
func NewPostgresVersionSupervisor(ctx context.Context, blobs fs.FS) (*Supervisor, error) {
	return newPostgresSupervisor(ctx, blobs, postgresVersion)
}

// NewPostgresInitSupervisor is only for PID 1 after provisioning and
// checking both owner records on a fresh disposable disk.
func NewPostgresInitSupervisor(ctx context.Context, blobs fs.FS) (*Supervisor, error) {
	return newPostgresSupervisor(ctx, blobs, postgresInit)
}

// RunPostgresInit consumes this boot even on cancellation. Check the exit
// code and cluster files before accepting the disk. Discard it on failure.
func (s *Supervisor) RunPostgresInit(ctx context.Context, budget Budget) (JobResult, error) {
	if !s.jobOnly || s.postgres == nil || s.program != postgresInit || s.stopping || s.sequence != 0 {
		return JobResult{}, syscall.EINVAL
	}
	result, err := s.runJob(ctx, budget, postgresInit, VolumeA)
	return s.finish(ctx, result, err)
}

func newPostgresSupervisor(ctx context.Context, blobs fs.FS, program string) (*Supervisor, error) {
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
	if program != "" {
		tree, err := openPostgresRuntime(ctx, blobs)
		if err != nil {
			signal.Stop(s.changed)
			return nil, err
		}
		s.postgres = &tree.base
		s.jobOnly, s.program = true, program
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

// NewPostgresStorageSupervisor is for a disposable disk after PID 1 has
// verified both owner records. It admits only built-in Go probes.
func NewPostgresStorageSupervisor(create bool) (*Supervisor, error) {
	s, err := New([]byte("storage"), Application{})
	if err != nil {
		return nil, err
	}
	s.pgPhase = "reopen"
	if create {
		s.pgPhase = "create"
	}
	return s, nil
}

func (s *Supervisor) admitsStorage(mode string, volume Volume) bool {
	if s.pgPhase == "" {
		return false
	}
	switch mode {
	case "pg-a-" + s.pgPhase:
		return volume == VolumeA
	case "pg-b-" + s.pgPhase:
		return volume == VolumeB
	case "pg-check-ordinary", "pg-check-version", "pg-check-suffix", "pg-check-null":
		return s.pgPhase == "create" && volume == NoVolume
	}
	return false
}

func (s *Supervisor) needsNull(mode string) bool {
	if mode == postgresInit {
		return s.postgres != nil && s.jobOnly && s.program == postgresInit
	}
	return s.pgPhase == "create" && (mode == "pg-check-null" || mode == "pg-setup")
}

// RunPostgresSetupProbe runs a built-in Go job on the first owner's
// volume before any other process. Only a successful run leaves the
// supervisor available for the storage checks. Discard the disk on error.
func (s *Supervisor) RunPostgresSetupProbe(ctx context.Context, budget Budget) (JobResult, error) {
	if s.pgPhase != "create" || s.stopping || s.sequence != 0 {
		return JobResult{}, syscall.EINVAL
	}
	result, err := s.runJob(ctx, budget, "pg-setup", VolumeA)
	if err == nil {
		err = contextErr(ctx)
	}
	if err == nil && result.ExitCode != 0 {
		err = errors.New("PostgreSQL setup failed")
	}
	if err != nil {
		return s.finish(ctx, JobResult{}, err)
	}
	return result, nil
}
