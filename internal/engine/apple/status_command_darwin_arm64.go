package apple

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
)

var (
	// ErrStatusUnknown reports that the helper started and gave no exact
	// answer. The preparation may hold an attempt, so never retry it.
	ErrStatusUnknown = errors.New("unknown build status outcome")

	// ErrStatusCleanup reports a stored record whose private helper copy
	// is still on disk.
	ErrStatusCleanup = errors.New("build status helper copy not removed")

	errStatusRefused = errors.New("build status helper refused")
)

// The helper prints one of these lines when it knows the outcome.
const (
	statusStoredLine  = "status record stored and read back\n"
	statusRefusedLine = "guest status create refused\n"
)

const statusInputLimit = 5 * time.Second

// RunStatusCreate reads one record from in and asks a private copy of the
// pinned helper to store it. The caller supplies the digest from a trusted
// build, independently of the checkout and state. The child rechecks the
// preparation, boot files and port. It owns the claim, disk and VM.
//
// A nil error means that the helper reported a stored record. Any error
// other than ErrStatusUnknown and ErrStatusCleanup means that this call
// did not start an attempt.
func RunStatusCreate(ctx context.Context, root, base, bundle string, pin [32]byte, inputs string, in io.Reader) error {
	entry, err := readStatusEntry(ctx, in, statusInputLimit)
	if err != nil {
		return err
	}
	// Leave ten seconds beyond the helper's own deadline. Once interrupted,
	// it has to stop the launcher, detach the disk and close its journal.
	command := statusCommand{stage: stageStatus, limit: 70 * time.Second, stop: 8 * time.Second}
	return command.run(ctx, root, base, bundle, pin, inputs, entry)
}

// readStatusEntry accepts exactly one record and EOF. A blocked reader
// cannot outlast the limit or a cancellation.
func readStatusEntry(ctx context.Context, in io.Reader, limit time.Duration) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	input := make(chan string, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(in, buildstatus.RecordSize+1))
		if err != nil {
			data = nil // refused below, even after a whole record
		}
		input <- string(data)
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case entry := <-input:
		if _, err := buildstatus.ParseRecord(entry); err != nil {
			return "", err
		}
		return entry, nil
	}
}

type statusCommand struct {
	stage       func(bundle, dir string, pin [32]byte) error
	limit, stop time.Duration
}

// run starts the helper at most once and never touches a claim.
func (c statusCommand) run(ctx context.Context, root, base, bundle string, pin [32]byte, inputs, entry string) (result error) {
	p, err := readSample(root, base, statusPlan)
	if err != nil || !filepath.IsAbs(inputs) || filepath.Clean(inputs) != inputs || !outsidePreparation(bundle, root, base) {
		return errProbeBundle
	}
	dir, err := os.MkdirTemp("/private/tmp", "sf-status-")
	if err != nil {
		return err
	}
	// This runs after the helper has been reaped.
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			if result == nil {
				result = ErrStatusCleanup
			}
			result = errors.Join(result, err)
		}
	}()
	if err := c.stage(bundle, dir, pin); err != nil {
		return err
	}
	// Another valid preparation must not replace the one checked above.
	now, err := readSample(root, base, statusPlan)
	if err != nil || now.manifestHash != p.manifestHash {
		return composeplan.ErrIdentity
	}

	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	var stdout, stderr statusOutput
	cmd := exec.CommandContext(ctx, filepath.Join(dir, probeCommand), "create-status", "-boot-inputs", inputs, root, base)
	cmd.Dir, cmd.Env = dir, []string{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(entry), &stdout, &stderr
	// A terminal interrupt must reach the helper once, through Cancel. A
	// second signal could end it before it prints the outcome.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = c.stop
	// Start also refuses a context that has already ended.
	if err := cmd.Start(); err != nil {
		return err
	}
	// The helper may claim the preparation from here on. Trust only an exact
	// transcript with its own exit code.
	err = cmd.Wait()
	if err == nil && stdout.is(statusStoredLine) && stderr.is("") {
		return nil
	}
	if cmd.ProcessState.ExitCode() == 1 && stdout.is("") && stderr.is(statusRefusedLine) {
		return errStatusRefused
	}
	return ErrStatusUnknown
}

func stageStatus(bundle, dir string, pin [32]byte) error {
	if err := stageBundle(bundle, dir, "status", pin); err != nil {
		return err
	}
	// The helper checks the template against its embedded digest.
	return copyProbeFile(bundle, dir, "blank.img", pin)
}

// statusOutputLimit is longer than any expected line, so a truncated
// stream never matches one.
const statusOutputLimit = 128

// statusOutput keeps the start of a stream and discards the rest. An error
// here would break the helper's pipe in the middle of an attempt.
type statusOutput struct{ data []byte }

func (o *statusOutput) Write(p []byte) (int, error) {
	o.data = append(o.data, p[:min(len(p), statusOutputLimit-len(o.data))]...)
	return len(p), nil
}

func (o *statusOutput) is(want string) bool { return string(o.data) == want }
