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

func probeGuestAPI(stdout io.Writer, root, base, bundle string, pin [32]byte, inputs string, idle bool) (int, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	defer stop()
	if err := apple.RunGuestProbe(ctx, root, base, bundle, pin, inputs, idle, stdout); err != nil {
		if idle {
			return 1, errors.New("guest API idle trial failed")
		}
		return 1, errors.New("guest API probe failed")
	}
	return 0, nil
}
