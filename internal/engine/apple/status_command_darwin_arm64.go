package apple

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
)

var (
	// ErrStatusUnknown reports that the helper started and gave no exact
	// answer. After a create the preparation may hold an attempt, so never
	// retry it. A read or a serve changes nothing there and can run again.
	ErrStatusUnknown = errors.New("unknown build status outcome")

	// ErrStatusCleanup reports a stored or verified record whose private
	// helper copy is still on disk.
	ErrStatusCleanup = errors.New("build status helper copy not removed")

	// ErrStatusLeftover joins the error of a failed serve whose private
	// helper copy is still on disk. It never confirms a visit.
	ErrStatusLeftover = errors.New("build status helper copy left after a failed serve")

	// ErrStatusUnprinted reports a serve with all visits verified and no
	// private copy left, but without a confirmed write of its last line.
	ErrStatusUnprinted = errors.New("build status result not printed")

	// ErrStatusPortBusy reports that a serve could not take the saved port
	// because it was in use, also after a requested wait. No URL was
	// published.
	ErrStatusPortBusy = errors.New("build status port is busy")

	errStatusRefused = errors.New("build status helper refused")
	errStatusVisits  = errors.New("invalid number of build status visits")
)

const (
	// statusVisits is the number of visits when the caller chooses none.
	statusVisits = 2

	// statusVisitsMax bounds the boots of one session. All of them share
	// one minute, so it does not promise that this many fit.
	statusVisitsMax = 8
)

// ParseStatusVisits accepts only one ASCII digit in the range of a serve.
func ParseStatusVisits(value string) (int, error) {
	if len(value) != 1 {
		return 0, errStatusVisits
	}
	visits := int(value[0]) - '0'
	if err := checkStatusVisits(visits); err != nil {
		return 0, err
	}
	return visits, nil
}

func checkStatusVisits(visits int) error {
	if visits < 1 || visits > statusVisitsMax {
		return errStatusVisits
	}
	return nil
}

// StatusVisits names a valid number of visits the way every result does.
func StatusVisits(visits int) string {
	switch visits {
	case 1:
		return "one visit"
	case 2:
		return "two visits"
	}
	return strconv.Itoa(visits) + " visits"
}

// The helper prints one of these lines when it knows the outcome.
const (
	statusStoredLine     = "status record stored and read back\n"
	statusRefusedLine    = "guest status create refused\n"
	statusVerifiedLine   = "status record verified\n"
	statusUnverifiedLine = "status record not verified\n"
	statusServedLine     = "status record verified on two visits\n"
	statusUnservedLine   = "status record not served\n"
	statusPortBusyLine   = "status port is busy\n" // only from serve-status-owned
)

// statusOperation is one fixed helper command with its success and
// refusal lines. A serve prints its URL line before done and has
// statusPortBusyLine as a second refusal.
type statusOperation struct {
	command, done, refused string

	// visits goes to the helper as a flag. It is empty for the default, so
	// that an older helper still accepts that call.
	visits string

	// waitPort goes to the helper as a flag too. An older helper refuses it.
	waitPort bool

	// warm goes to the helper as a flag, and an older one refuses it as well.
	warm bool
}

var (
	statusCreate = statusOperation{command: "create-status", done: statusStoredLine, refused: statusRefusedLine}
	statusRead   = statusOperation{command: "read-status", done: statusVerifiedLine, refused: statusUnverifiedLine}
	statusServe  = statusOperation{command: "serve-status-owned", done: statusServedLine, refused: statusUnservedLine}
)

// serveStatusOn is statusServe for this number of visits. A helper that
// ends with the result for another number fails the call. waitPort asks the
// helper to wait for a busy port, and warm to keep a guest between visits.
func serveStatusOn(visits int, waitPort, warm bool) (statusOperation, error) {
	if err := checkStatusVisits(visits); err != nil {
		return statusOperation{}, err
	}
	op := statusServe
	op.waitPort, op.warm = waitPort, warm
	if visits != statusVisits {
		op.visits = strconv.Itoa(visits)
		op.done = "status record verified on " + StatusVisits(visits) + "\n"
	}
	return op, nil
}

func (op statusOperation) serves() bool { return op.command == statusServe.command }

func (op statusOperation) args(inputs, root, base string) []string {
	args := []string{op.command}
	if op.visits != "" {
		args = append(args, "-visits", op.visits)
	}
	if op.waitPort {
		args = append(args, "-wait-port")
	}
	if op.warm {
		args = append(args, "-warm")
	}
	return append(args, "-boot-inputs", inputs, root, base)
}

const (
	statusInputLimit = 5 * time.Second

	// statusPrintLimit applies to each public line of a serve.
	statusPrintLimit = 3 * time.Second
)

// RunStatusCreate reads one record from in and asks a private copy of the
// pinned helper to store it. The caller supplies the digest from a trusted
// build, independently of the checkout and state. The child rechecks the
// preparation, boot files and port. It owns the claim, disk and VM.
//
// A nil error means that the helper reported a stored record. Any error
// other than ErrStatusUnknown and ErrStatusCleanup means that this call
// did not start an attempt.
func RunStatusCreate(ctx context.Context, root, base, bundle string, pin [32]byte, inputs string, in io.Reader) error {
	return runStatusHelper(ctx, statusCreate, root, base, bundle, pin, inputs, in, nil)
}

// RunStatusRead reads one record from in and asks a private copy of the
// pinned helper to verify it against a finished attempt. The digest rule of
// RunStatusCreate applies. The child boots a copy of the stored disk. It
// writes nothing to the preparation and does not use the saved port.
//
// A nil error means that the helper verified the record. ErrStatusCleanup
// means the same, with a private copy left behind. After any other error the
// record is not verified, and the caller can correct the cause and repeat.
func RunStatusRead(ctx context.Context, root, base, bundle string, pin [32]byte, inputs string, in io.Reader) error {
	return runStatusHelper(ctx, statusRead, root, base, bundle, pin, inputs, in, nil)
}

// RunStatusServe reads one record from in and asks a private copy of the
// pinned helper to verify it once for each visit to one private URL on the
// saved port. The number of visits is one to eight. The rules of
// RunStatusRead apply, but the port must be free. With waitPort the helper
// waits a limited time for a port that is in use but has no listener. The wait
// is part of the helper's minute and leaves less time for the visits. With
// warm the helper can answer visits within one second of each other with the
// same guest, and a client gets its reply before that guest ends.
//
// It writes the URL line to out while the helper waits for the visits. It
// writes the last line only after the helper reported exactly these visits,
// exited and its copy was removed. The URL is the only credential, so the
// caller must trust out. A write can block. The call gives up on it after
// three seconds or when ctx ends, and the line can still come out later.
// Never write to out again after an error. A closed reader shows up only on
// the next write. To withdraw a published URL, end ctx and wait for the
// return.
//
// A nil error means that out got both lines. ErrStatusCleanup and
// ErrStatusUnprinted mean that all visits were verified and that every guest
// ended cleanly. Any other error
// leaves the visits unconfirmed. If out got the URL, a client may already
// have a verified reply. ErrStatusPortBusy means that out got nothing because
// the port was in use. ErrStatusLeftover adds to any of these errors that a
// private copy was left behind. The helper has exited in every case.
//
// If this process dies, the helper withdraws the URL and exits on its own.
// Its private copy then stays on disk.
func RunStatusServe(ctx context.Context, root, base, bundle string, pin [32]byte, inputs string, visits int, waitPort, warm bool, in io.Reader, out io.Writer) error {
	op, err := serveStatusOn(visits, waitPort, warm)
	if err != nil {
		return err
	}
	if err := runStatusHelper(ctx, op, root, base, bundle, pin, inputs, in, out); err != nil {
		return err
	}
	if err := printStatus(ctx, out, op.done, statusPrintLimit); err != nil {
		return ErrStatusUnprinted
	}
	return nil
}

func runStatusHelper(ctx context.Context, op statusOperation, root, base, bundle string, pin [32]byte, inputs string, in io.Reader, out io.Writer) error {
	entry, err := readStatusEntry(ctx, in, statusInputLimit)
	if err != nil {
		return err
	}
	// Leave ten seconds beyond the helper's own deadline. Once interrupted,
	// it has to stop the launcher, detach the disk and close its journal.
	command := statusCommand{
		op: op, stage: stageStatus, limit: 70 * time.Second, stop: 8 * time.Second,
		out: out, print: statusPrintLimit,
	}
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
	op          statusOperation
	stage       func(bundle, dir string, pin [32]byte) error
	limit, stop time.Duration

	// Only a serve has these. The URL goes to out within the print limit.
	out   io.Writer
	print time.Duration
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
			} else if c.op.serves() {
				result = errors.Join(result, ErrStatusLeftover)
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
	cmd := exec.CommandContext(ctx, filepath.Join(dir, probeCommand), c.op.args(inputs, root, base)...)
	cmd.Dir, cmd.Env = dir, []string{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(entry), &stdout, &stderr
	done := func() bool { return stdout.is(c.op.done) }
	if c.out != nil {
		serve := &statusServeOutput{
			statusOutput: &stdout,
			origin:       fmt.Sprintf("http://127.0.0.1:%d/", p.manifest.Ports[0].Host),
			done:         c.op.done,
			publish:      func(line string) error { return printStatus(ctx, c.out, line, c.print) },
			stop:         cancel,
		}
		cmd.Stdout, done = serve, serve.complete
		// The helper gets the read end as descriptor 3 and stops when it
		// closes. Nobody writes to it. Hold the write end until Wait returns.
		lifetime, owner, err := os.Pipe()
		if err != nil {
			return err
		}
		defer owner.Close()
		defer lifetime.Close()
		cmd.ExtraFiles = []*os.File{lifetime}
	}
	// A terminal interrupt must reach the helper once, through Cancel. A
	// second signal could end it before it prints the outcome.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = c.stop
	// Start also refuses a context that has already ended.
	if err := cmd.Start(); err != nil {
		return err
	}
	// A create may claim the preparation from here on. Trust only an exact
	// transcript of this operation with its own exit code.
	err = cmd.Wait()
	if err == nil && done() && stderr.is("") {
		return nil
	}
	if cmd.ProcessState.ExitCode() == 1 && stdout.is("") && stderr.is(c.op.refused) {
		return errStatusRefused
	}
	// An ended call may have interrupted the helper, so it gives no reason.
	if c.op.serves() && ctx.Err() == nil && cmd.ProcessState.ExitCode() == 1 && stdout.is("") && stderr.is(statusPortBusyLine) {
		return ErrStatusPortBusy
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

// statusPathDigits is the length of the private path of a serve.
const statusPathDigits = 32

// statusServeOutput checks the stdout of a serve byte by byte and publishes
// the URL line as soon as it is complete. The first wrong byte or a failed
// publication stops the helper, because the call can no longer succeed.
// Like statusOutput, it keeps reading until the helper exits.
type statusServeOutput struct {
	*statusOutput
	origin, done string // the fixed text before and after the private path
	publish      func(line string) error
	stop         func()

	checked int // bytes of data that match so far
	failed  bool
}

func (o *statusServeOutput) Write(p []byte) (int, error) {
	o.statusOutput.Write(p) // it never fails
	for !o.failed && o.checked < len(o.data) {
		o.failed = !o.expects(o.checked, o.data[o.checked])
		o.checked++
		if line := len(o.origin) + statusPathDigits + 1; !o.failed && o.checked == line {
			o.failed = o.publish(string(o.data[:line])) != nil
		}
		if o.failed {
			o.stop()
		}
	}
	return len(p), nil
}

// expects reports whether b can be byte i of the only valid output.
func (o *statusServeOutput) expects(i int, b byte) bool {
	if i < len(o.origin) {
		return b == o.origin[i]
	}
	if i -= len(o.origin); i < statusPathDigits {
		return '0' <= b && b <= '9' || 'a' <= b && b <= 'f'
	}
	rest := "\n" + o.done
	i -= statusPathDigits
	return i < len(rest) && b == rest[i]
}

// complete is safe to call once the helper's output has ended. The helper
// can exit with success before stop reaches it, so check failed too.
func (o *statusServeOutput) complete() bool {
	return !o.failed && o.checked == len(o.origin)+statusPathDigits+1+len(o.done)
}

// printStatus writes one line. It gives up at the limit or when ctx ends. A
// blocked write then keeps its goroutine, because an inherited pipe may have
// no deadline. The line can still come out if somebody reads the pipe before
// this process exits.
func printStatus(ctx context.Context, out io.Writer, line string, limit time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	written := make(chan error, 1)
	go func() {
		n, err := io.WriteString(out, line)
		if err == nil && n != len(line) {
			err = io.ErrShortWrite
		}
		written <- err
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-written:
		return err
	}
}
