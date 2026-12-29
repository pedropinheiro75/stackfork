//go:build enginevm

// Command stackfork-guest checks or runs a disposable checkout for the Apple VM trial.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple"
)

// Only the explicit status and job builds select their own commands. Neither
// has the API commands, and the API build has none of theirs.
var workload = "api"

func main() {
	check := flag.NewFlagSet("check", flag.ContinueOnError)
	check.SetOutput(io.Discard)
	var kernel string
	check.Func("boot-inputs", "directory of pinned Linux boot files", func(dir string) error {
		if dir == "" || kernel != "" {
			return flag.ErrHelp
		}
		kernel = dir
		return nil
	})
	var command string
	if len(os.Args) > 1 {
		command = os.Args[1]
	}
	if workload == "job" {
		blobs := helloFlag(command, check)
		valid := command != "" && check.Parse(os.Args[2:]) == nil
		os.Exit(runJob(command, valid, kernel, *blobs, check.Args()))
	}
	var visits int
	var waitPort, warm bool
	var run func(root, base, kernel string) int
	switch command {
	case "create-status":
		run = createStatus
	case "read-status":
		run = readStatus
	case "serve-status":
		run = serveStatus
	case "serve-status-owned":
		check.Func("visits", "number of reads before the URL closes", func(value string) error {
			n, err := apple.ParseStatusVisits(value)
			if err != nil || visits != 0 {
				return flag.ErrHelp
			}
			visits = n
			return nil
		})
		check.BoolFunc("wait-port", "wait a limited time for a busy port", func(value string) error {
			if value != "true" || waitPort {
				return flag.ErrHelp
			}
			waitPort = true
			return nil
		})
		check.BoolFunc("warm", "keep a guest for a visit that follows soon", func(value string) error {
			if value != "true" || warm {
				return flag.ErrHelp
			}
			warm = true
			return nil
		})
		run = func(root, base, kernel string) int {
			if visits == 0 {
				visits = defaultVisits
			}
			return serveOwnedStatus(root, base, kernel, visits, waitPort, warm)
		}
	case "pair-serve-owned", "pair-warm-owned":
		check.Func("visits", "number of visits to both URLs together", func(value string) error {
			n, err := apple.ParsePairVisits(value)
			if err != nil || visits != 0 {
				return flag.ErrHelp
			}
			visits = n
			return nil
		})
	}
	if workload == "status" && run != nil {
		if check.Parse(os.Args[2:]) != nil || kernel == "" || check.NArg() != 2 {
			form := command
			if command == "serve-status-owned" {
				form += " [-visits N] [-wait-port] [-warm]"
			}
			usage := fmt.Sprintf("usage: stackfork-guest %s -boot-inputs DIR ROOT STATE_DIR\n", form)
			if command == "serve-status" || command == "serve-status-owned" {
				_ = writeBounded(context.Background(), os.Stderr, usage)
			} else {
				fmt.Fprint(os.Stderr, usage)
			}
			os.Exit(2)
		}
		os.Exit(run(check.Arg(0), check.Arg(1), kernel))
	}
	if workload != "api" {
		if workload != "status" || command != "check-status-inputs" || check.Parse(os.Args[2:]) != nil || check.NArg() != 0 {
			fmt.Fprintln(os.Stderr, "usage: stackfork-guest check-status-inputs [-boot-inputs DIR]")
			os.Exit(2)
		}
		exe, err := os.Executable()
		if err != nil || apple.CheckStatusBundle(filepath.Dir(exe), kernel) != nil {
			fmt.Fprintln(os.Stderr, "invalid status trial inputs")
			os.Exit(1)
		}
		if kernel == "" {
			fmt.Println("verified local status files")
		} else {
			fmt.Println("verified status boot inputs")
		}
		return
	}
	counted := command == "pair-serve-owned" || command == "pair-warm-owned"
	if command == "pair-owned" || command == "pair-idle-owned" || command == "pair-save-owned" || command == "pair-reopen-owned" || command == "pair-verify-owned" || counted {
		if check.Parse(os.Args[2:]) != nil || kernel == "" || check.NArg() != 4 || counted && visits == 0 {
			form := command
			if counted {
				form += " -visits N"
			}
			_ = writeBounded(context.Background(), os.Stderr, "usage: stackfork-guest "+form+" -boot-inputs DIR ROOT_A STATE_A ROOT_B STATE_B\n")
			os.Exit(2)
		}
		serve, verified, refusal, claims := apple.ServePair, apple.PairVerified, "guest pair refused\n", true
		switch command {
		case "pair-idle-owned":
			serve, verified = apple.ServePairIdle, apple.PairIdleVerified
		case "pair-save-owned":
			serve = func(ctx context.Context, inputs [2]apple.PairInput, bundle, kernel string, _ io.Writer) error {
				return apple.ServePairSave(ctx, inputs, bundle, kernel)
			}
			verified = apple.PairSaved
		case "pair-reopen-owned":
			serve, verified, refusal, claims = apple.ServePairReopen, apple.PairReopened, "guest pair not reopened\n", false
		case "pair-verify-owned":
			serve = func(ctx context.Context, inputs [2]apple.PairInput, bundle, kernel string, _ io.Writer) error {
				return apple.ServePairVerify(ctx, inputs, bundle, kernel)
			}
			verified, refusal, claims = apple.PairReopened, "guest pair not verified\n", false
		case "pair-serve-owned":
			serve = func(ctx context.Context, inputs [2]apple.PairInput, bundle, kernel string, out io.Writer) error {
				return apple.ServePairDemand(ctx, inputs, bundle, kernel, visits, out)
			}
			verified, refusal, claims = apple.PairServed(visits), "guest pair not served\n", false
		case "pair-warm-owned":
			serve = func(ctx context.Context, inputs [2]apple.PairInput, bundle, kernel string, out io.Writer) error {
				return apple.ServePairWarm(ctx, inputs, bundle, kernel, visits, out)
			}
			verified, refusal, claims = apple.PairWarmed(visits), "guest pair not served\n", false
		}
		os.Exit(serveOwnedPair(check.Args(), kernel, serve, verified, refusal, claims))
	}
	switch command {
	case "probe", "cycle", "repeat", "handoff", "rehearse-loss", "recover", "verify-recovery", "cancel-recovery", "resume", "verify-checkpoint", "cancel-checkpoint":
		var autoIdle, recoverable, readURL bool
		var after uint32
		var checkpoint string
		if command == "repeat" || command == "handoff" {
			check.BoolVar(&recoverable, "recoverable", false, "print a recovery receipt at the second sleep")
		}
		if command == "repeat" || command == "handoff" {
			check.Func("checkpoint-after", "detach after this many renewed sessions", func(value string) error {
				n, err := strconv.ParseUint(value, 10, 32)
				if err != nil || n < 2 || after != 0 {
					return flag.ErrHelp
				}
				after = uint32(n)
				return nil
			})
		}
		if command == "repeat" || command == "handoff" {
			check.BoolVar(&readURL, "read-url", false, "keep one read URL across idle shutdowns")
		}
		if command == "repeat" {
			check.BoolVar(&autoIdle, "auto-idle", false, "expire an unused warm read after a second")
		}
		if check.Parse(os.Args[2:]) != nil || kernel == "" || check.NArg() != 2 || (after != 0 && (!readURL || recoverable)) ||
			(command == "repeat" && readURL && !autoIdle) {
			if command == "repeat" {
				fmt.Fprintln(os.Stderr, "usage: stackfork-guest repeat [-auto-idle -read-url [-recoverable | -checkpoint-after N] | [-auto-idle] [-recoverable]] -boot-inputs DIR ROOT STATE_DIR")
			} else if command == "handoff" {
				fmt.Fprintln(os.Stderr, "usage: stackfork-guest handoff [-recoverable] [-read-url [-checkpoint-after N]] -boot-inputs DIR ROOT STATE_DIR")
			} else {
				fmt.Fprintln(os.Stderr, "usage: stackfork-guest probe|cycle|rehearse-loss|recover|verify-recovery|cancel-recovery|resume|verify-checkpoint|cancel-checkpoint -boot-inputs DIR ROOT STATE_DIR")
			}
			os.Exit(2)
		}
		exe, err := os.Executable()
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
		run, limit := apple.ProbePrepared, 20*time.Second
		switch command {
		case "cycle":
			run, limit = apple.CyclePrepared, 45*time.Second
		case "repeat":
			run, limit = apple.RepeatPrepared, 70*time.Second
			if recoverable && readURL {
				run = apple.RecoverableReadURLPrepared
			} else if recoverable {
				run = func(ctx context.Context, root, base, bundle, kernel string, out io.Writer) error {
					return apple.RecoverablePrepared(ctx, root, base, bundle, kernel, out, autoIdle)
				}
			} else if after != 0 {
				run = func(ctx context.Context, root, base, bundle, kernel string, out io.Writer) error {
					var err error
					checkpoint, err = apple.RepeatCheckpointPrepared(ctx, root, base, bundle, kernel, out, after)
					return err
				}
			} else if readURL {
				run = apple.RepeatReadURLPrepared
			} else if autoIdle {
				run = apple.RepeatIdlePrepared
			}
		case "rehearse-loss":
			run, limit = apple.RehearseLoss, 45*time.Second
		case "handoff", "recover", "verify-recovery", "cancel-recovery", "resume", "verify-checkpoint", "cancel-checkpoint":
			limit = 140 * time.Second
			if recoverable || readURL {
				// Allow for stdin, port reclaim and the full repeat cycle.
				limit = 165 * time.Second
			}
			run = func(ctx context.Context, root, base, bundle, kernel string, out io.Writer) error {
				entry, err := readEntry(ctx)
				if err != nil {
					return err
				}
				if command == "recover" {
					return apple.RecoverPrepared(ctx, root, base, bundle, kernel, boundedOutput{ctx, os.Stdout}, entry)
				}
				if command == "verify-recovery" {
					return apple.VerifyRecovery(ctx, root, base, bundle, kernel, entry)
				}
				if command == "cancel-recovery" {
					return apple.CancelRecovery(ctx, root, base, bundle, kernel, entry)
				}
				if command == "verify-checkpoint" {
					return apple.VerifyCheckpoint(ctx, root, base, bundle, kernel, entry)
				}
				if command == "cancel-checkpoint" {
					return apple.CancelCheckpoint(ctx, root, base, bundle, kernel, entry)
				}
				if command == "resume" {
					return apple.ResumePrepared(ctx, root, base, bundle, kernel, boundedOutput{ctx, os.Stdout}, entry)
				}
				checkpoint, err = apple.HandoffPrepared(ctx, root, base, bundle, kernel, out, entry, apple.HandoffOptions{Recoverable: recoverable, ReadURL: readURL, CheckpointAfter: after})
				return err
			}
		}
		ctx, cancel := context.WithTimeout(ctx, limit)
		// An idle trial limits the wait for all its output, unless it has
		// one-use URLs and a receipt.
		boundedIdle := autoIdle && (readURL || !recoverable)
		var out io.Writer = os.Stdout
		if boundedIdle {
			out = &idleOutput{ctx: ctx, file: os.Stdout}
		}
		if err == nil {
			err = run(ctx, check.Arg(0), check.Arg(1), filepath.Dir(exe), kernel, out)
		}
		cancel()
		// Only the line below can still give the caller the receipt of a saved
		// idle checkpoint. Keep the signals caught until this process exits, so
		// that a late or repeated one cannot end it first. The line has its own
		// limit.
		idleCheckpoint := command == "repeat" && checkpoint != ""
		if !idleCheckpoint {
			stop()
		}
		if errors.Is(err, errOutput) {
			// Only recover, resume and a boundedIdle trial get here. Any code
			// is spent or revoked, and the owner has already tried its normal
			// cleanup. Print no reason, because stderr may be the same full
			// pipe.
			os.Exit(1)
		}
		if errors.Is(err, apple.ErrHandoff) {
			fmt.Fprintln(os.Stderr, "guest handoff refused")
			os.Exit(1)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "guest probe failed")
			os.Exit(1)
		}
		var confirmed string
		switch command {
		case "verify-recovery":
			confirmed = "recovery receipt verified\n"
		case "cancel-recovery":
			confirmed = "recovery receipt cancelled\n"
		case "verify-checkpoint":
			confirmed = "checkpoint verified\n"
		case "cancel-checkpoint", "recover", "resume":
			confirmed = "stopped\n"
		case "repeat":
			if idleCheckpoint {
				confirmed = "checkpoint " + checkpoint + "\n"
			} else if boundedIdle {
				confirmed = "stopped\n"
			}
		}
		if confirmed != "" {
			// The deadline above no longer applies. Any stop or checkpoint is
			// already saved, so a failure here only leaves it unconfirmed. A
			// checkpoint then stays on disk without its receipt. Print no
			// reason, because stderr may be the same full pipe.
			if writeBounded(context.Background(), os.Stdout, confirmed) != nil {
				os.Exit(1)
			}
			return
		}
		if checkpoint != "" {
			if _, err := fmt.Println("checkpoint", checkpoint); err != nil {
				os.Exit(1)
			}
			return
		}
		fmt.Println("stopped")
		return
	}
	if command != "check" || check.Parse(os.Args[2:]) != nil || check.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR")
		os.Exit(2)
	}
	port, err := apple.CheckPrepared(check.Arg(0), check.Arg(1))
	if err != nil {
		fmt.Fprintln(os.Stderr, "checkout does not match the prepared API trial")
		os.Exit(1)
	}
	if kernel != "" {
		exe, err := os.Executable()
		if err != nil || apple.CheckBundle(filepath.Dir(exe), kernel) != nil {
			fmt.Fprintln(os.Stderr, "guest boot files do not match the trial build")
			os.Exit(1)
		}
		fmt.Println("verified guest boot files")
	}
	fmt.Printf("prepared api on 127.0.0.1:%d\n", port)
}

// createStatus returns the exit code. Its messages never include the
// record. They separate a refusal, which leaves the preparation unused,
// from an attempt with an unknown outcome.
func createStatus(root, base, kernel string) int {
	err := runStatus(context.Background(), apple.CreateStatus, root, base, kernel)
	if errors.Is(err, apple.ErrStatusAttempt) {
		fmt.Fprintln(os.Stderr, "guest status create failed, do not retry this preparation")
		return 1
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "guest status create refused")
		return 1
	}
	if _, err := fmt.Println("status record stored and read back"); err != nil {
		fmt.Fprintln(os.Stderr, "status record stored, but the result was not printed")
		return 1
	}
	return 0
}

// readStatus returns the exit code. A read changes nothing under the
// preparation, so one message covers a refusal and a failed boot.
func readStatus(root, base, kernel string) int {
	if err := runStatus(context.Background(), apple.ReadStatus, root, base, kernel); err != nil {
		fmt.Fprintln(os.Stderr, "status record not verified")
		return 1
	}
	if _, err := fmt.Println("status record verified"); err != nil {
		fmt.Fprintln(os.Stderr, "status record verified, but the result was not printed")
		return 1
	}
	return 0
}

// defaultVisits is the only number for serve-status. Only the owned command
// accepts another one, can wait for the port or can keep a guest warm.
const defaultVisits = 2

// serveStatus serves until the visits, a signal or the time limit end it.
func serveStatus(root, base, kernel string) int {
	return serveStatusFor(context.Background(), root, base, kernel, defaultVisits, false, false, false)
}

// ownerPipe is the inherited read end of a pipe. The process that started
// serve-status-owned, pair-owned, pair-idle-owned, pair-save-owned,
// pair-reopen-owned, pair-verify-owned, pair-serve-owned, pair-warm-owned,
// serve-job-owned or serve-hello-owned holds the only write end. No other
// command uses it.
const ownerPipe = 3

// ownerContext ends when the caller dies, because the system then closes the
// write end. It has already ended if descriptor 3 is not a pipe. Call it
// before any other file can get the number.
func ownerContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	var info syscall.Stat_t
	if err := syscall.Fstat(ownerPipe, &info); err != nil || info.Mode&syscall.S_IFMT != syscall.S_IFIFO {
		cancel()
		return ctx, cancel
	}
	syscall.CloseOnExec(ownerPipe)
	owner := os.NewFile(ownerPipe, "owner")
	go func() {
		// The owner never writes, so data ends the work too.
		_, _ = owner.Read(make([]byte, 1))
		cancel()
	}()
	return ctx, cancel
}

// serveOwnedStatus is serveStatus for a caller that may die. The system then
// closes the write end, which cancels the work like a signal does. Only this
// command names a busy port.
func serveOwnedStatus(root, base, kernel string, visits int, waitPort, warm bool) int {
	ctx, cancel := ownerContext()
	defer cancel()
	return serveStatusFor(ctx, root, base, kernel, visits, waitPort, warm, true)
}

// serveOwnedPair runs two prepared API samples in one guest for a caller that
// may die. It returns the exit code. The URLs on stdout are private, so no
// message includes them. A save and a verification have none. The last line is
// verified. It comes only after every visit or read and the clean end of every
// guest, with the ports and the journal released. refusal is the message of every
// failure that uses no preparation.
// claims is set for a trial. A reader of a finished pair has no other failure.
func serveOwnedPair(args []string, kernel string, serve func(ctx context.Context, inputs [2]apple.PairInput, bundle, kernel string, out io.Writer) error, verified, refusal string, claims bool) int {
	ctx, cancel := ownerContext()
	defer cancel()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	defer stop()
	exe, err := os.Executable()
	if err == nil {
		pair := [2]apple.PairInput{{Root: args[0], State: args[1]}, {Root: args[2], State: args[3]}}
		err = serve(ctx, pair, filepath.Dir(exe), kernel, boundedOutput{ctx, os.Stdout})
		if err == nil && ctx.Err() != nil {
			// A stop that comes this late still leaves the result unconfirmed.
			err = ctx.Err()
			if claims {
				err = apple.ErrPairAttempt
			}
		}
	}
	if err != nil {
		message := refusal
		if errors.Is(err, apple.ErrPairAttempt) {
			message = "guest pair failed, do not use these preparations again\n"
		}
		_ = writeBounded(context.Background(), os.Stderr, message)
		return 1
	}
	if writeBounded(context.Background(), os.Stdout, verified+"\n") != nil {
		return 1
	}
	return 0
}

// serveStatusFor returns the exit code. The URL on stdout is private, so no
// message includes it. The last line comes only after the last verified
// visit and the clean end of its guest, with the port and the journal
// released.
func serveStatusFor(ctx context.Context, root, base, kernel string, visits int, waitPort, warm, owned bool) int {
	refusal := "status record not served\n"
	serve := func(ctx context.Context, root, base, bundle, kernel, entry string) error {
		err := apple.ServeStatus(ctx, root, base, bundle, kernel, entry, visits, waitPort, warm, boundedOutput{ctx, os.Stdout})
		// The withdrawal ignores ctx, so it can succeed after a cancellation.
		ended := ctx.Err()
		if owned && ended == nil && errors.Is(err, apple.ErrStatusPortBusy) {
			refusal = "status port is busy\n"
		}
		return errors.Join(err, ended)
	}
	if err := runStatus(ctx, serve, root, base, kernel); err != nil {
		_ = writeBounded(context.Background(), os.Stderr, refusal)
		return 1
	}
	served := "status record verified on " + apple.StatusVisits(visits)
	if err := writeBounded(context.Background(), os.Stdout, served+"\n"); err != nil {
		_ = writeBounded(context.Background(), os.Stderr, served+", but the result was not printed\n")
		return 1
	}
	return 0
}

// outputLimit applies to each line that a serve, a recover, a resume or an idle
// trial with idleOutput prints, and to the final line of a receipt check or
// cancellation. The first two lines of the idle trial share one limit. A pair
// prints all of its URLs in one write, which has this limit too.
const outputLimit = 3 * time.Second

// errOutput marks a line that boundedOutput gave up on or could not write.
var errOutput = errors.New("output not written")

// writeBounded gives up at outputLimit or when ctx ends. An inherited pipe
// may be shared, so its flags stay as they are and a blocked write keeps its
// goroutine. The caller must then exit without another write to file. The
// line can still come out if somebody reads the pipe before that exit.
func writeBounded(ctx context.Context, file io.StringWriter, line string) error {
	ctx, cancel := context.WithTimeout(ctx, outputLimit)
	defer cancel()
	written := make(chan error, 1)
	go func() {
		_, err := file.WriteString(line)
		written <- err
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-written:
		return err
	}
}

// boundedOutput publishes one Write without holding its owner for longer than
// writeBounded allows.
type boundedOutput struct {
	ctx  context.Context
	file io.StringWriter
}

func (o boundedOutput) Write(p []byte) (int, error) {
	// An abandoned write needs its own copy of p.
	if err := writeBounded(o.ctx, o.file, string(p)); err != nil {
		return 0, errors.Join(errOutput, err)
	}
	return len(p), nil
}

// idleOutput is boundedOutput for an idle trial, except the one with one-use
// URLs and a receipt. The first two lines are the PUT and GET URLs of the first
// boot. The owner can start them 11 seconds after the launch, and the launcher
// exits after 15. Two full limits do not fit, so both lines share one that
// starts with the first line. Each later line, such as a receipt, has its own.
type idleOutput struct {
	ctx   context.Context
	file  io.StringWriter
	lines int // of the first two
	until time.Time
}

// Write expects one whole line. The owner never prints two at the same time.
func (o *idleOutput) Write(p []byte) (int, error) {
	ctx := o.ctx
	if o.lines < 2 {
		if o.lines == 0 {
			o.until = time.Now().Add(outputLimit)
		}
		o.lines++
		pair, cancel := context.WithDeadline(ctx, o.until)
		defer cancel()
		ctx = pair
	}
	return boundedOutput{ctx, o.file}.Write(p)
}

// runStatus passes the record from stdin to one operation of this bundle.
// The deadline and ctx cover only that work. The signals are back to normal on
// return, so that they can end a write to a full or closed pipe.
func runStatus(ctx context.Context, run func(ctx context.Context, root, base, bundle, kernel, entry string) error, root, base, kernel string) error {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	entry, err := readEntry(ctx)
	if err != nil {
		return err
	}
	return run(ctx, root, base, filepath.Dir(exe), kernel, entry)
}

// Read exactly one small record and EOF. A blocked stdin must not prevent
// exit on a signal or keep the command alive without a prepared service.
func readEntry(ctx context.Context) (string, error) {
	input := make(chan string, 1)
	go func() {
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 257))
		if err != nil || len(data) > 256 {
			input <- ""
			return
		}
		input <- string(data)
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(5 * time.Second):
		// All consumers reject an empty record before touching state.
		return "", nil
	case entry := <-input:
		return entry, nil
	}
}
