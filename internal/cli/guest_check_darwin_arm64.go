package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple"
)

func checkGuestAPI(stdout io.Writer, root, base string) (int, error) {
	port, err := apple.CheckPrepared(root, base)
	if err != nil {
		return 1, errors.New("checkout does not match the prepared guest API trial")
	}
	fmt.Fprintf(stdout, "Prepared guest API at 127.0.0.1:%d. Startup was not checked.\n", port)
	return 0, nil
}

func probeGuestAPI(stdout io.Writer, root, base, bundle string, pin [32]byte, inputs, mode string) (int, error) {
	var trial apple.GuestTrial
	var failure string
	switch mode {
	case "--guest-probe":
		trial, failure = apple.ProbeTrial, "guest API probe failed"
	case "--guest-idle":
		trial, failure = apple.IdleTrial, "guest API idle trial failed"
	case "--guest-recoverable":
		trial, failure = apple.RecoverableTrial, "guest API idle trial failed"
	case "--guest-handoff":
		trial, failure = apple.HandoffTrial, "guest API handoff failed"
	case "--guest-recover":
		trial, failure = apple.RecoveryTrial, "guest API recovery failed"
	default:
		return 2, errors.New("invalid guest trial")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	defer stop()
	if err := apple.RunGuestProbe(ctx, root, base, bundle, pin, inputs, trial, stdout); err != nil {
		return 1, errors.New(failure)
	}
	return 0, nil
}
