//go:build darwin || linux

// Package wake coordinates admission and idle sleep for one guest launch.
package wake

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// Gate belongs to one supervisor. All changes to the project must go
// through this gate until it retires. Never reuse it after retirement.
type Gate struct {
	store   *recovery.Store
	timeout time.Duration
	ready   chan struct{}
	life    context.Context
	cancel  context.CancelFunc

	mu          sync.Mutex
	demand      *demand
	record      recovery.Record
	deadline    time.Time
	timer       *time.Timer
	failure     error
	interrupted bool
	saveFailed  bool // a failed sleep or stop needs separate reconciliation
	active      int
	last        time.Time
}

// Open checks the supervisor's trusted route against the saved owner.
// A stale gate cannot reserve a launch even if the project sleeps again.
func Open(store *recovery.Store, key recovery.Key, timeout time.Duration) (*Gate, error) {
	if store == nil || timeout <= 0 {
		return nil, recovery.ErrInvalid
	}
	r, err := store.Load(key)
	if err != nil {
		return nil, err
	}
	if r.Phase != recovery.Sleeping {
		return nil, recovery.ErrNotSleeping
	}
	g := newGate(store, r)
	g.timeout = timeout
	return g, nil
}

// PublishStart commits readiness for an explicit start after the supervisor
// has authenticated the guest and checked the service. The caller must own
// the Starting reservation. For a reservation from Join use Gate.Ready.
func PublishStart(store *recovery.Store, starting recovery.Record) (*Gate, error) {
	if store == nil || starting.Phase != recovery.Starting {
		return nil, recovery.ErrInvalid
	}
	r, err := store.Update(starting, recovery.Ready)
	if err != nil {
		return nil, err
	}
	g := newGate(store, r)
	g.last = time.Now()
	close(g.ready)
	return g, nil
}

func newGate(store *recovery.Store, r recovery.Record) *Gate {
	life, cancel := context.WithCancel(context.Background())
	return &Gate{store: store, record: r, ready: make(chan struct{}), life: life, cancel: cancel}
}

// Join reserves the launch for the first caller and signals Claim on an
// armed gate. Otherwise the first caller must notify the supervisor.
// The supervisor owns startup even if the client disconnects.
func (g *Gate) Join(ctx context.Context) (reservation recovery.Record, first bool, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return recovery.Record{}, false, err
	}
	if g.failure != nil {
		return recovery.Record{}, false, g.failure
	}
	if g.record.Phase != recovery.Sleeping {
		return g.record, false, nil
	}
	r, err := g.store.Wake(g.record)
	if err != nil {
		g.retire(err)
		return recovery.Record{}, false, err
	}
	g.record = r
	g.startTimer()
	if g.demand != nil {
		close(g.demand.requested)
	}
	return r, true, nil
}

// Caller holds g.mu and has reserved a Starting record.
func (g *Gate) startTimer() {
	g.deadline = time.Now().Add(g.timeout)
	g.timer = time.AfterFunc(g.timeout, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.failure == nil && g.record.Phase == recovery.Starting {
			g.finish(recovery.Stopped, context.DeadlineExceeded)
		}
	})
}

// Done tells the supervisor to abort startup or tear down this launch.
func (g *Gate) Done() <-chan struct{} { return g.life.Done() }

// Ready publishes the authenticated launch only after the journal commits.
func (g *Gate) Ready(r recovery.Record) error {
	return g.publish(r, nil)
}

func (g *Gate) publish(r recovery.Record, owner *Process) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failure != nil {
		return g.failure
	}
	if r != g.record || r.Phase != recovery.Starting {
		return recovery.ErrStale
	}
	if g.demand != nil && (!g.demand.claimed || g.demand.process != owner) {
		return recovery.ErrInvalid
	}
	if time.Now().Before(g.deadline) {
		ready, err := g.store.Update(r, recovery.Ready)
		if err != nil {
			g.finish(recovery.Stopped, err)
			return g.failure
		}
		g.record = ready
	}
	if !time.Now().Before(g.deadline) {
		g.finish(recovery.Stopped, context.DeadlineExceeded)
		return g.failure
	}
	// Retirement can race with the journal write. Do not release
	// waiters if the observed boot or its control stream went away.
	if owner != nil {
		if err := owner.live(); err != nil {
			g.interrupted = true
			g.retire(err)
			return err
		}
	}
	g.timer.Stop()
	g.last = time.Now()
	close(g.ready)
	return nil
}

// Dispatch waits for readiness and runs one admitted operation without
// holding the gate lock. The operation must honor cancellation.
func (g *Gate) Dispatch(ctx context.Context, run func(context.Context, recovery.Record) error) error {
	return g.dispatch(ctx, run, true)
}

// Observe applies the same admission checks to inventory reads. Polling
// must not keep a project awake. Sleep can cancel an observation.
func (g *Gate) Observe(ctx context.Context, run func(context.Context, recovery.Record) error) error {
	return g.dispatch(ctx, run, false)
}

func (g *Gate) dispatch(ctx context.Context, run func(context.Context, recovery.Record) error, traffic bool) error {
	if run == nil {
		return recovery.ErrInvalid
	}
	g.mu.Lock()
	if g.record.Phase == recovery.Sleeping && g.failure == nil {
		g.mu.Unlock()
		return recovery.ErrInvalid
	}
	if traffic {
		g.active++
	}
	g.mu.Unlock()
	admitted := false
	if traffic {
		defer func() {
			g.mu.Lock()
			g.active--
			if admitted {
				g.last = time.Now()
			}
			g.mu.Unlock()
		}()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-g.life.Done():
	case <-g.ready:
	}
	g.mu.Lock()
	r, err := g.record, g.failure
	if err == nil {
		// A read failure rejects this request. Retire the launch only
		// when a successful read proves that it was superseded.
		var saved recovery.Record
		saved, err = g.store.Load(r.Key)
		if err == nil && saved != r {
			err = recovery.ErrStale
			g.retire(err)
		}
	}
	g.mu.Unlock()
	if err != nil {
		return err
	}
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(g.life, cancel)
	defer stop()
	if g.life.Err() != nil {
		return context.Canceled
	}
	if err := request.Err(); err != nil {
		return err
	}
	admitted = true
	return run(request, r)
}

// Stop also aborts a pending or failed launch. If persistence fails,
// admission still closes. Reconcile the saved state before another start.
func (g *Gate) Stop() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failure != nil {
		if !g.interrupted && g.record.Phase == recovery.Sleeping && g.failure == context.Canceled {
			return g.finish(recovery.Stopped, context.Canceled)
		}
		if g.record.Phase == recovery.Stopped {
			return nil
		}
		return g.failure
	}
	return g.finish(recovery.Stopped, context.Canceled)
}

// SleepIfIdle checks one supervisor tick. It saves sleep only for a ready
// project with no outstanding traffic and a full quiet interval. The same
// lock guards dispatch entry, completion and the decision to close admission.
func (g *Gate) SleepIfIdle(quiet time.Duration) (bool, error) {
	if quiet <= 0 {
		return false, recovery.ErrInvalid
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failure != nil {
		return false, g.failure
	}
	if g.record.Phase != recovery.Ready || g.active != 0 || time.Since(g.last) < quiet {
		return false, nil
	}
	err := g.finish(recovery.Sleeping, context.Canceled)
	return err == nil, err
}

// Sleep retires a ready launch. Open a new gate after teardown.
func (g *Gate) Sleep() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failure != nil {
		return g.failure
	}
	if g.record.Phase != recovery.Ready {
		return recovery.ErrInvalid
	}
	return g.finish(recovery.Sleeping, context.Canceled)
}

// Caller holds mu. A failed save can leave the old intent on disk.
func (g *Gate) finish(phase recovery.Phase, cause error) error {
	var r recovery.Record
	var err error
	if phase == recovery.Stopped && g.record.Phase == recovery.Sleeping && g.demand != nil && g.demand.route.Generation > g.record.Generation {
		// Arm installed the next generation before any request arrived.
		r, err = g.store.StopArmed(g.record)
	} else {
		r, err = g.store.Update(g.record, phase)
	}
	if err == nil {
		g.record = r
	} else {
		g.saveFailed = true
		cause = errors.Join(cause, err)
	}
	g.retire(cause)
	return err
}

func (g *Gate) retire(cause error) {
	if g.timer != nil {
		g.timer.Stop()
	}
	g.failure = cause
	g.cancel()
}

// Interrupt abandons this gate on host suspend or transport replacement.
// Preserve the recorded intent for Recover after the old VM exits. The
// supervisor must reconcile any earlier write failure separately.
func (g *Gate) Interrupt() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.interrupted = true
	if g.failure == nil {
		g.retire(context.Canceled)
	}
}
