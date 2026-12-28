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

func prepareGuestAPI(stdout io.Writer, root string) (int, error) {
	base, err := apple.PrepareSample(root)
	if err != nil {
		return 1, errors.New("cannot prepare the guest API trial")
	}
	defer catchClosedOutput()()
	return printGuestState(stdout, base)
}

func prepareGuestStatus(stdout io.Writer, root string) (int, error) {
	base, err := apple.PrepareStatusSample(root)
	if err != nil {
		return 1, errors.New("cannot prepare the guest status trial")
	}
	defer catchClosedOutput()()
	return printGuestState(stdout, base)
}

// Go ends the process when a write to a closed stdout pipe raises SIGPIPE.
// Until the returned function runs, that write returns an error instead.
func catchClosedOutput() (stop func()) {
	_, stop = signal.NotifyContext(context.Background(), syscall.SIGPIPE)
	return stop
}

// Without its path the caller cannot find the new directory, so remove it.
func printGuestState(stdout io.Writer, base string) (int, error) {
	if _, err := fmt.Fprintln(stdout, base); err != nil {
		os.RemoveAll(base)
		return 1, errors.New("cannot print the guest trial directory")
	}
	return 0, nil
}

func checkGuestAPI(stdout io.Writer, root, base string) (int, error) {
	port, err := apple.CheckPrepared(root, base)
	if err != nil {
		return 1, errors.New("checkout does not match the prepared guest API trial")
	}
	defer catchClosedOutput()()
	if _, err := fmt.Fprintf(stdout, "Prepared guest API at 127.0.0.1:%d. Startup was not checked.\n", port); err != nil {
		return 1, errors.New("cannot print the guest API check")
	}
	return 0, nil
}

func checkGuestStatus(stdout io.Writer, root, base string) (int, error) {
	port, err := apple.CheckPreparedStatus(root, base)
	if err != nil {
		return 1, errors.New("checkout does not match the prepared guest status trial")
	}
	defer catchClosedOutput()()
	if _, err := fmt.Fprintf(stdout, "Prepared guest status at 127.0.0.1:%d. Startup was not checked.\n", port); err != nil {
		return 1, errors.New("cannot print the guest status check")
	}
	return 0, nil
}

// createGuestStatus prints only fixed text. No message includes the record,
// a path or anything the helper wrote.
func createGuestStatus(stdout io.Writer, root, base, bundle string, pin [32]byte, inputs string) (int, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	err := apple.RunStatusCreate(ctx, root, base, bundle, pin, inputs, os.Stdin)
	// Restore the signals before printing, so that they can end a write to
	// a full pipe.
	stop()
	switch {
	case errors.Is(err, apple.ErrStatusUnknown):
		return 1, errors.New("guest status create has an unknown outcome. Do not repeat --guest-status-create on this preparation. Check the original record with --guest-status-read")
	case errors.Is(err, apple.ErrStatusCleanup):
		return 1, errors.New("guest status record stored, but the private helper copy was not removed")
	case err != nil:
		return 1, errors.New("guest status create refused, this call started no attempt")
	}
	defer catchClosedOutput()()
	if _, err := fmt.Fprintln(stdout, "status record stored and read back"); err != nil {
		return 1, errors.New("guest status record stored, but the result was not printed")
	}
	return 0, nil
}

// readGuestStatus prints only fixed text, like createGuestStatus. A read
// leaves the preparation as it was, so one message covers every failure
// before the record is verified.
func readGuestStatus(stdout io.Writer, root, base, bundle string, pin [32]byte, inputs string) (int, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	err := apple.RunStatusRead(ctx, root, base, bundle, pin, inputs, os.Stdin)
	stop() // before printing, as in createGuestStatus
	switch {
	case errors.Is(err, apple.ErrStatusCleanup):
		return 1, errors.New("guest status record verified, but the private helper copy was not removed")
	case err != nil:
		return 1, errors.New("guest status record not verified")
	}
	defer catchClosedOutput()()
	if _, err := fmt.Fprintln(stdout, "status record verified"); err != nil {
		return 1, errors.New("guest status record verified, but the result was not printed")
	}
	return 0, nil
}

// serveGuestStatus prints the private URL while the helper runs and a fixed
// line after the last visit. No message includes the URL. The signals stay
// caught until the end, because every write to stdout has its own limit.
// After a failure stdout may still hold a blocked write, so leave it alone.
func serveGuestStatus(stdout io.Writer, root, base, bundle string, pin [32]byte, inputs string, visits int, waitPort, warm bool) (int, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	defer stop()
	err := apple.RunStatusServe(ctx, root, base, bundle, pin, inputs, visits, waitPort, warm, os.Stdin, stdout)
	served := "guest status record verified on " + apple.StatusVisits(visits)
	switch {
	case errors.Is(err, apple.ErrStatusCleanup):
		return 1, errors.New(served + ", but the private helper copy was not removed")
	case errors.Is(err, apple.ErrStatusUnprinted):
		return 1, errors.New(served + ", but the result was not printed")
	case errors.Is(err, apple.ErrStatusLeftover):
		return 1, errors.New("guest status record not served, and the private helper copy was not removed")
	case errors.Is(err, apple.ErrStatusPortBusy) && ctx.Err() == nil:
		return 1, errors.New("guest status port is busy. Wait for the port or use --guest-status-read")
	case err != nil:
		return 1, errors.New("guest status record not served")
	}
	return 0, nil
}

func probeGuestAPI(stdout io.Writer, root, base, bundle string, pin [32]byte, inputs string, opts guestTrial) (int, error) {
	var trial apple.GuestTrial
	var failure string
	switch opts.mode {
	case "--guest-probe":
		trial, failure = apple.ProbeTrial, "guest API probe failed"
	case "--guest-idle":
		trial, failure = apple.IdleTrial, "guest API idle trial failed"
		if opts.readURL {
			trial = apple.IdleReadURLTrial
		}
		if opts.checkpointAfter != 0 {
			// The trial can fail before or after it saves a checkpoint, or
			// before it starts. The error does not tell which.
			failure = "guest API idle trial failed. Do not repeat its requests. Wait for any helper and launcher to exit. If you have a complete checkpoint line, send only its code on stdin to doctor --guest-checkpoint verify. Without that line, the trial cannot be resumed"
		}
	case "--guest-recoverable":
		trial, failure = apple.RecoverableTrial, "guest API idle trial failed"
		if opts.readURL {
			trial = apple.RecoverableIdleReadURLTrial
		}
	case "--guest-handoff":
		failure = "guest API handoff failed"
		switch {
		case opts.readURL && opts.recoverable:
			trial = apple.RecoverableReadURLTrial
		case opts.readURL:
			trial = apple.ReadURLTrial
		case opts.recoverable:
			trial = apple.RecoverableHandoffTrial
		default:
			trial = apple.HandoffTrial
		}
	case "--guest-recover":
		trial, failure = apple.RecoveryTrial, "guest API recovery failed"
		switch opts.recoveryAction {
		case "verify":
			trial, failure = apple.VerifyRecoveryTrial, "guest API recovery receipt not verified"
		case "cancel":
			// The stop may be saved even if the command then fails.
			trial, failure = apple.CancelRecoveryTrial, "guest API recovery cancellation not confirmed"
		}
	case "--guest-checkpoint":
		failure = "guest API checkpoint failed"
		switch opts.checkpointAction {
		case "verify":
			trial = apple.VerifyCheckpointTrial
		case "resume":
			trial = apple.ResumeCheckpointTrial
		case "cancel":
			trial = apple.CancelCheckpointTrial
		default:
			return 2, errors.New("invalid checkpoint action")
		}
	default:
		return 2, errors.New("invalid guest trial")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	defer stop()
	if err := apple.RunGuestProbe(ctx, root, base, bundle, pin, inputs, trial, opts.checkpointAfter, stdout); err != nil {
		return 1, errors.New(failure)
	}
	return 0, nil
}

// pairGuestAPI prints the private URLs while the helper runs and a fixed line
// after every visit. With the form idle the first project also sleeps and wakes
// once. The form save prints only the fixed line and waits for no visit. The form
// reopen verifies the values of a finished pair on a copy. The form verify does
// that without a visit and prints only the fixed line, and the form serve does it
// again for each of its visits. The form warm is a serve whose guest can stay
// for the next visit. The other forms ignore visits. No message includes a URL or
// a path. As in serveGuestStatus, the signals stay caught until the end, because
// every write to stdout has its own limit.
func pairGuestAPI(stdout io.Writer, paths [4]string, bundle string, pin [32]byte, inputs, form string, visits int) (int, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	defer stop()
	pair := [2]apple.PairInput{{Root: paths[0], State: paths[1]}, {Root: paths[2], State: paths[3]}}
	run, verified := apple.RunPair, "guest API pair verified"
	failure := "guest API pair refused, this call used neither preparation"
	changed := "guest API pair not reopened"
	switch form {
	case "idle":
		run = apple.RunPairIdle
	case "save":
		run, verified = apple.RunPairSave, "guest API pair saved"
	case "reopen":
		run, verified = apple.RunPairReopen, "guest API pair reopened"
		failure = changed + ", this call changed neither preparation"
	case "verify":
		// This never returns ErrPairCleanup or ErrPairUnprinted, because only the
		// printed line may confirm the pair.
		run, changed = apple.RunPairVerify, "guest API pair not verified"
		failure = changed + ", this call changed neither preparation. Repeat only verify"
	case "serve":
		run = func(ctx context.Context, pair [2]apple.PairInput, bundle string, pin [32]byte, inputs string, out io.Writer) error {
			return apple.RunPairServe(ctx, pair, bundle, pin, inputs, visits, out)
		}
		verified, changed = "guest API pair verified on "+apple.StatusVisits(visits), "guest API pair not served"
		failure = changed + ", this call changed neither preparation"
	case "warm":
		run = func(ctx context.Context, pair [2]apple.PairInput, bundle string, pin [32]byte, inputs string, out io.Writer) error {
			return apple.RunPairWarm(ctx, pair, bundle, pin, inputs, visits, out)
		}
		verified = "guest API pair verified on " + apple.StatusVisits(visits) + " in a warm session"
		changed = "guest API pair not served"
		failure = changed + ", this call changed neither preparation"
	}
	err := run(ctx, pair, bundle, pin, inputs, stdout)
	switch {
	case err == nil:
		return 0, nil
	case errors.Is(err, apple.ErrPairCleanup):
		failure = verified + ", but the private helper copy was not removed"
	case errors.Is(err, apple.ErrPairUnprinted):
		failure = verified + ", but the result was not printed"
	case errors.Is(err, apple.ErrPairChanged):
		failure = changed + ". A checkout or a saved file changed during the call"
	case errors.Is(err, apple.ErrPairAttempt):
		failure = "guest API pair failed. Do not use these two preparations again"
	}
	if errors.Is(err, apple.ErrPairLeftover) {
		failure += ". The private helper copy was not removed"
	}
	return 1, errors.New(failure)
}
