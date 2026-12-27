package forward

import (
	"context"
	"errors"
	"syscall"
	"time"
)

// Reclaim reserves an exact port after the supervisor has stopped its
// previous owner. Use Reserve for a normal start. The caller must set a
// deadline and verify that the prepared service still owns the allocation.
// No application request is sent or retried.
func Reclaim(ctx context.Context, service Service, port int, validate func() error) (*Port, error) {
	return reclaim(ctx, service, port, validate, Reserve)
}

// ReclaimConflict is Reclaim for a caller that reports why the wait ended.
// If the wait expires and the last bind found the port in use, the error
// also matches syscall.EADDRINUSE. A failed check keeps its own error.
func ReclaimConflict(ctx context.Context, service Service, port int, validate func() error) (*Port, error) {
	return reclaimConflict(ctx, service, port, validate, Reserve)
}

func reclaimConflict(ctx context.Context, service Service, port int, validate func() error, bind func(Service, int) (*Port, error)) (*Port, error) {
	if validate == nil {
		return nil, ErrRoute
	}
	var last error
	check := func() error {
		err := validate()
		if err != nil {
			// The check can return its own deadline error after a busy bind.
			last = nil
		}
		return err
	}
	p, err := reclaim(ctx, service, port, check, func(service Service, port int) (*Port, error) {
		p, err := bind(service, port)
		last = err
		return p, err
	})
	// A cancellation or a failed validation has its own reason.
	if errors.Is(last, syscall.EADDRINUSE) && err == context.DeadlineExceeded {
		err = errors.Join(last, err)
	}
	return p, err
}

func reclaim(ctx context.Context, service Service, port int, validate func() error, bind func(Service, int) (*Port, error)) (*Port, error) {
	if _, ok := ctx.Deadline(); !ok || port < 1 || port > 65535 || validate == nil || service.Project == [32]byte{} || service.Slot == 0 {
		return nil, ErrRoute
	}
	current := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := validate(); err != nil {
			return err
		}
		return ctx.Err()
	}
	for {
		if err := current(); err != nil {
			return nil, err
		}
		p, err := bind(service, port)
		if err == nil {
			if err := current(); err != nil {
				// No handler can run before Activate, so there is no
				// user work to drain even if the deadline has expired.
				return nil, errors.Join(err, p.Close(context.Background()))
			}
			return p, nil
		}
		// A peer accepting connections is a conflict. The exclusive
		// bind can also fail while old connections are in TIME_WAIT.
		if !errors.Is(err, syscall.EADDRINUSE) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
