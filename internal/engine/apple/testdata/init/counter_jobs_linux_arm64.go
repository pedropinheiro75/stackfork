package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"runtime"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/pgtrial"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// PID 1 supplies the verified image and disk handoff for a single visit.
// Wait for boot admission before acquiring any resources that need Abort.
type counterJobs struct {
	blobs   fs.FS
	image   guest.CounterImage
	handoff guest.PostgresHandoff

	supervisor *guest.Supervisor
	stop       *os.File
	db, app    *guest.Child
}

var _ pgtrial.VisitJobs = (*counterJobs)(nil)

func (j *counterJobs) StartDatabase(ctx context.Context, boot pgtrial.VisitBoot, pipes [2]*os.File) error {
	if j.supervisor != nil || boot.Control != j.handoff.Control {
		return recovery.ErrInvalid
	}
	s, err := guest.NewPostgresCounterSupervisor(ctx, j.blobs, j.image)
	if err != nil {
		return err
	}
	j.supervisor = s
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	j.stop = r
	if err = ctx.Err(); err == nil {
		j.db, err = s.StartCounterDatabase(j.handoff, boot.Fresh, boot.Prior, w, pipes)
	}
	return errors.Join(err, w.Close())
}

func (j *counterJobs) StartApplication(ctx context.Context, prior int64, pipes [4]*os.File) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if j.db == nil || j.supervisor == nil || j.app != nil {
		return recovery.ErrInvalid
	}
	app, err := j.supervisor.StartCounterApplication(prior, pipes)
	j.app = app
	return err
}

func (j *counterJobs) Abort(ctx context.Context) error {
	var err error
	if j.stop != nil {
		err = j.stop.Close()
		j.stop = nil
	}
	if j.supervisor != nil {
		if shutdown := j.supervisor.Shutdown(ctx, time.Second); shutdown != nil {
			return errors.Join(err, shutdown)
		}
		j.supervisor = nil
	}
	return err
}

func (j *counterJobs) Finish(ctx context.Context) (control [32]byte, db, app pgtrial.JobExit, err error) {
	if j.db == nil || j.app == nil || j.supervisor == nil || j.stop == nil {
		return control, db, app, recovery.ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// Shutdown would signal a job that is still finishing normally.
	if err = waitCounterJobs(ctx, j.supervisor); err != nil {
		return
	}
	if err = counterAcknowledged(j.stop); err != nil {
		return
	}
	if err = j.Abort(ctx); err != nil {
		return
	}
	if db, err = counterExit(j.db); err != nil {
		return
	}
	if app, err = counterExit(j.app); err != nil {
		return
	}
	control, err = stoppedCounterControl(j.handoff)
	return control, db, app, errors.Join(err, ctx.Err())
}

type counterReaper interface {
	Reap(context.Context) (bool, error)
	Changed() <-chan os.Signal
}

func waitCounterJobs(ctx context.Context, s counterReaper) error {
	for {
		empty, err := s.Reap(ctx)
		if err != nil || empty {
			return errors.Join(err, ctx.Err())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.Changed():
		}
	}
}

// After ECHILD even a single open writer is an error. Never wait for it.
func counterAcknowledged(r *os.File) error {
	defer runtime.KeepAlive(r)
	fd := int(r.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		return err
	}
	var b [2]byte
	if n, err := syscall.Read(fd, b[:]); err != nil || n != 1 || b[0] != 1 {
		return errors.Join(recovery.ErrInvalid, err)
	}
	if n, err := syscall.Read(fd, b[:]); err != nil || n != 0 {
		return errors.Join(recovery.ErrInvalid, err)
	}
	return nil
}

func counterExit(c *guest.Child) (pgtrial.JobExit, error) {
	usage, ok := c.Usage()
	if !ok || !c.Status.Exited() || c.Status.ExitStatus() != 0 || c.OOMKills != 0 {
		return pgtrial.JobExit{}, recovery.ErrInvalid
	}
	return pgtrial.JobExit{
		Reaped: true, Status: c.Status, OOMKills: c.OOMKills,
		Usage: pgtrial.JobUsage(usage),
	}, nil
}

// Retirement releases the job's mount and lease. Reacquire the lease
// before checking the owners and reading the new control file.
func stoppedCounterControl(h guest.PostgresHandoff) (digest [32]byte, err error) {
	volume, err := os.OpenRoot("/volumes/a")
	if err != nil {
		return digest, err
	}
	defer func() { err = errors.Join(err, volume.Close()) }()
	lease, err := lockPostgresVolume(volume)
	if err != nil {
		return digest, err
	}
	defer func() { err = errors.Join(err, lease.Close()) }()
	info, err := lease.Stat()
	if err != nil {
		return digest, err
	}
	st := info.Sys().(*syscall.Stat_t)
	entry, err := os.Lstat("/volumes/a")
	if err != nil || !os.SameFile(info, entry) || st.Uid != 2_000_001 || st.Gid != st.Uid {
		return digest, recovery.ErrInvalid
	}
	return readCounterControl(volume, h)
}

func readCounterControl(volume *os.Root, h guest.PostgresHandoff) ([32]byte, error) {
	for _, key := range []recovery.Key{h.A, h.B} {
		record, err := h.Store.Load(key)
		if err != nil || record.Generation != 1 || record.Phase != recovery.Stopped {
			return [32]byte{}, errors.Join(recovery.ErrInvalid, err)
		}
	}
	digest, err := guest.PostgresControlDigest(volume)
	if err != nil || digest == h.Control {
		return [32]byte{}, errors.Join(recovery.ErrInvalid, err)
	}
	return digest, nil
}
