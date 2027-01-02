//go:build linux || darwin

package visithttp

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

// Guest owns one authenticated counter launch. Stop confirms database
// shutdown. Reap must terminate any remaining work, verify both jobs and
// launcher exited and check the detached disk. It runs even on failure.
// Done closes on guest exit. All operations must honor cancellation.
// After a drain timeout Reap must be safe alongside a winding-down visit.
type Guest interface {
	Done() <-chan struct{}
	VisitJSON(context.Context) ([]byte, error)
	Stop(context.Context) error
	Reap(context.Context) error
}

// Launch returns a fresh guest after checking its identity and prior count.
// The context bounds startup only. On error clean up any partial launch.
type Launch func(context.Context, recovery.Record, int64) (Guest, error)

// ServeSleeping owns a verified sleeping counter until cancellation requests
// a manual stop. The caller owns the private journal, monitors port.Wait and
// closes the port on return. Reconcile after any error before another launch.
func ServeSleeping(ctx context.Context, store *recovery.Store, port *forward.Port, sleep recovery.Record, prior int64, quiet time.Duration, launch Launch) (int64, error) {
	if port == nil || launch == nil || sleep.Phase != recovery.Sleeping || sleep.Project != port.Service().Project || prior < 0 || quiet <= 0 {
		return 0, recovery.ErrInvalid
	}
	if prior == math.MaxInt64 {
		return 0, errors.New("counter exhausted")
	}
	for {
		gate, err := wake.Open(store, sleep.Key, 7*time.Second)
		if err != nil {
			return 0, err
		}
		c := cycle{gate: gate}
		route := forward.Route{Service: port.Service(), Generation: sleep.Generation + 1}
		handler, session, err := New(port, route, prior, c.visit)
		if err != nil {
			return 0, err
		}
		if err = gate.Arm(sleep, port, route, handler); err != nil {
			return 0, err
		}
		total, again, err := c.serve(ctx, session, prior, quiet, launch)
		if err != nil {
			return 0, err
		}
		if !again {
			// Teardown has its own time budget. A clean shutdown can still
			// finish after the supervisor's deadline.
			if ctx.Err() == context.DeadlineExceeded {
				return 0, context.DeadlineExceeded
			}
			return total, nil
		}
		sleep.Generation = route.Generation
		prior = total
	}
}

type cycle struct {
	gate  *wake.Gate
	guest Guest
}

// Ready publishes guest to Dispatch. Only admitted POSTs reach Join.
func (c *cycle) visit(ctx context.Context) ([]byte, error) {
	if _, _, err := c.gate.Join(ctx); err != nil {
		// An expired request may never have signaled Claim. This failed
		// admission ends the session, so release the waiting supervisor.
		return nil, errors.Join(err, c.gate.Stop())
	}
	var body []byte
	err := c.gate.Dispatch(ctx, func(call context.Context, _ recovery.Record) error {
		var err error
		body, err = c.guest.VisitJSON(call)
		return err
	})
	return body, err
}

func (c *cycle) serve(ctx context.Context, session *Session, prior int64, quiet time.Duration, launch Launch) (int64, bool, error) {
	start, err := c.gate.Claim(ctx)
	if err != nil {
		if ctx.Err() == context.Canceled && err == context.Canceled {
			err = nil
		}
		return prior, false, errors.Join(err, c.gate.Stop(), c.drain())
	}
	boot, cancel := context.WithTimeout(ctx, 7*time.Second)
	go func() {
		select {
		case <-boot.Done():
		case <-c.gate.Done():
			cancel()
		}
	}()
	guest, err := launch(boot, start, prior)
	bootErr := boot.Err()
	cancel()
	if err != nil || guest == nil {
		return 0, false, errors.Join(errors.New("counter launch failed"), err, c.gate.Stop(), c.drain())
	}
	c.guest = guest
	err = bootErr
	if err == nil {
		select {
		case <-guest.Done():
			err = errors.New("counter guest exited before readiness")
		default:
			err = c.gate.Ready(start)
		}
	}
	var total int64
	if err == nil {
		total, err = c.wait(ctx, session, quiet)
	}
	sleep := err == nil && ctx.Err() == nil && total < math.MaxInt64
	if sleep {
		err = c.gate.Sleep()
	} else {
		err = errors.Join(err, c.gate.Stop())
	}
	err = errors.Join(err, c.drain())
	if err == nil {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = guest.Stop(stop)
		cancel()
	}
	reap, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	err = errors.Join(err, guest.Reap(reap))
	cancel()
	// A sleep record alone does not prove the disk can be reused.
	if sleep && (err != nil || ctx.Err() != nil) {
		return total, false, errors.Join(err, c.gate.Stop())
	}
	return total, sleep, err
}

func (c *cycle) drain() error {
	drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.gate.Drain(drain)
}

func (c *cycle) wait(ctx context.Context, session *Session, quiet time.Duration) (int64, error) {
	tick := time.NewTicker(max(time.Millisecond, min(quiet, 100*time.Millisecond)))
	defer tick.Stop()
	for {
		select {
		case <-c.guest.Done():
			return 0, errors.New("counter guest exited")
		case <-session.Failed():
			return 0, errors.New("counter visit failed")
		case <-c.gate.Done():
			return 0, errors.New("counter gate retired")
		case <-ctx.Done():
			quiet = 0
		case <-tick.C:
		}
		total, ok, err := session.RetireIfIdle(quiet)
		if err != nil || ok {
			return total, err
		}
		if quiet == 0 {
			return 0, errors.New("stop interrupted a visit")
		}
	}
}
