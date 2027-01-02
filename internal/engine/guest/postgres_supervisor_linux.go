package guest

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/signal"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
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
	return newPostgresSupervisor(ctx, blobs, "", CounterImage{})
}

// NewPostgresVersionSupervisor allows RunJob to ask the pinned server
// for its version once. The boot has no database volume or network.
func NewPostgresVersionSupervisor(ctx context.Context, blobs fs.FS) (*Supervisor, error) {
	return newPostgresSupervisor(ctx, blobs, postgresVersion, CounterImage{})
}

// NewPostgresInitSupervisor is only for PID 1 after provisioning and
// checking both owner records on a fresh disposable disk.
func NewPostgresInitSupervisor(ctx context.Context, blobs fs.FS) (*Supervisor, error) {
	return newPostgresSupervisor(ctx, blobs, postgresInit, CounterImage{})
}

// NewPostgresSessionSupervisor stages the client and server for one
// StartPostgresSessionProbe on a fresh reopen boot. Only the built-in
// Go fixture runs. The private binds keep the package files noexec.
func NewPostgresSessionSupervisor(ctx context.Context, blobs fs.FS) (*Supervisor, error) {
	return newPostgresSupervisor(ctx, blobs, "pg-session", CounterImage{})
}

// NewPostgresCounterSupervisor stages a diskless counter separately from
// the session files. Only use it on a fresh boot. Discard the boot on error.
// Neither the stand-in probes nor ordinary jobs can use this supervisor.
func NewPostgresCounterSupervisor(ctx context.Context, blobs fs.FS, image CounterImage) (*Supervisor, error) {
	return newPostgresSupervisor(ctx, blobs, "pg-counter", image)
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

func newPostgresSupervisor(ctx context.Context, blobs fs.FS, program string, counter CounterImage) (*Supervisor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if blobs == nil || (program == "pg-counter") != (len(counter.program) != 0) {
		return nil, syscall.EINVAL
	}
	reserved := uint64(postgresBaseMiB+postgresScratchMiB) << 20
	var job JobImage
	if program == "pg-counter" {
		// The immutable job base holds init and visitapp. Allow 16 MiB
		// for the mount and 4 MiB each for the input and verified copy.
		reserved += 24 << 20
		job = JobImage{name: "visitapp", program: counter.program}
	}
	s, err := newSupervisor([]byte("postgres"), Application{}, StatusImage{}, job)
	if err != nil {
		return nil, err
	}
	// Keep the whole staging allowance off the job budget even after
	// inspection ends. The boot can still hold the original layer in RAM.
	if s.free.Memory < reserved {
		signal.Stop(s.changed)
		return nil, errors.New("insufficient memory for PostgreSQL files")
	}
	s.free.Memory -= reserved
	profile := postgresDataOnly
	switch program {
	case "pg-session":
		profile = postgresSessionFiles
		s.pgPhase = "session"
	case "pg-counter":
		profile = postgresSessionFiles
		s.pgPhase = "counter"
	case postgresVersion, postgresInit:
		tree, err := openPostgresRuntime(ctx, blobs)
		if err != nil {
			signal.Stop(s.changed)
			return nil, err
		}
		s.postgres = &tree.base
		s.jobOnly, s.program = true, program
		return s, nil
	case "":
	default:
		signal.Stop(s.changed)
		return nil, syscall.EINVAL
	}
	path, release, err := openPostgresMount(ctx, blobs, profile)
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
	if s.pgPhase != "create" && s.pgPhase != "reopen" {
		return false
	}
	switch mode {
	case "pg-a-create":
		return s.pgPhase == "create" && volume == VolumeA
	case "pg-b-" + s.pgPhase:
		return volume == VolumeB
	case "pg-check-ordinary", "pg-check-version", "pg-check-suffix", "pg-check-null":
		return s.pgPhase == "create" && volume == NoVolume
	}
	return false
}

// PostgresHandoff binds the two boot identities to the expected stopped
// control file on A. PID 1 keeps the committed store open throughout.
type PostgresHandoff struct {
	Store   *recovery.Store
	A, B    recovery.Key
	Control [32]byte
}

// StartPostgresReopenProbe starts only the built-in reader for volume A.
// Recheck the handoff on this launch's mount before creating a process.
func (s *Supervisor) StartPostgresReopenProbe(budget Budget, ready *os.File, h PostgresHandoff) (*Child, error) {
	return s.startPostgresProbe("pg-a-reopen", budget, ready, h)
}

// StartPostgresSessionProbe reserves the first launch on reopen for a
// single Go fixture and its stand-in server and client processes.
func (s *Supervisor) StartPostgresSessionProbe(budget Budget, ready *os.File, h PostgresHandoff) (*Child, error) {
	if s.sequence != 0 {
		return nil, syscall.EINVAL
	}
	return s.startPostgresProbe("pg-session", budget, ready, h)
}

func (s *Supervisor) startPostgresProbe(mode string, budget Budget, ready *os.File, h PostgresHandoff) (*Child, error) {
	ordinary := s.pgPhase == "reopen" && s.postgres == nil
	if !ordinary && !(mode == "pg-session" && s.sessionFiles()) {
		return nil, syscall.EINVAL
	}
	if h.Store == nil || h.A.Volume != uint32(VolumeA) || h.B.Volume != uint32(VolumeB) {
		return nil, syscall.EINVAL
	}
	return s.place(mode, budget, ready, VolumeA, nil, nil, nil, &postgresLaunch{handoff: &h})
}

func (h *PostgresHandoff) verify(root *jobRoot) error {
	for _, key := range []recovery.Key{h.A, h.B} {
		r, err := h.Store.Load(key)
		if err != nil {
			return err
		}
		if r.Generation != 1 || r.Phase != recovery.Stopped {
			return recovery.ErrInvalid
		}
	}
	volume, err := os.OpenRoot(root.path() + "/data")
	if err != nil {
		return err
	}
	digest, err := PostgresControlDigest(volume)
	if err = errors.Join(err, volume.Close()); err != nil {
		return err
	}
	if digest != h.Control {
		return recovery.ErrInvalid
	}
	return nil
}

func (s *Supervisor) sessionFiles() bool {
	return s.pgPhase == "session" && s.postgres != nil && !s.jobOnly
}

func (s *Supervisor) needsNull(mode string) bool {
	if mode == counterDB {
		return s.counterFiles()
	}
	if mode == "pg-session" {
		return s.pgPhase == "reopen" || s.sessionFiles()
	}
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
