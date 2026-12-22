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
