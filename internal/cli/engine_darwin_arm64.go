package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple"
)

// serveEngineJob prints the socket's URL while the helper waits for a client,
// and nothing else on stdout. No message includes a path or anything from the
// client or the job. The signals stay caught until the end, because every
// write has its own limit.
func serveEngineJob(stdout io.Writer, bundle string, pin [32]byte, inputs string) (int, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	defer stop()
	err := apple.RunJob(ctx, bundle, pin, inputs, stdout)
	var failure string
	switch {
	case err == nil:
		return 0, nil
	case errors.Is(err, apple.ErrJobCleanup):
		failure = "guest job delivered, but its private files were not removed"
	case errors.Is(err, apple.ErrJobRefused):
		failure = "guest job endpoint not started. Check the bundle, its SHA-256 and the boot inputs"
	case errors.Is(err, apple.ErrJobUnused):
		failure = "guest job endpoint closed, no Docker client used it in time"
	default:
		failure = "guest job not confirmed. Do not rely on the output of the Docker client"
	}
	if errors.Is(err, apple.ErrJobLeftover) {
		failure += ". Its private files were not removed"
	}
	return 1, errors.New(failure)
}
