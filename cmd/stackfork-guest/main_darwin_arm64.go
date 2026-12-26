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

// Only the explicit status build selects the status commands. It has no
// API commands, and the API build has none of these.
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
	if workload == "status" && (command == "create-status" || command == "read-status") {
		if check.Parse(os.Args[2:]) != nil || kernel == "" || check.NArg() != 2 {
			fmt.Fprintf(os.Stderr, "usage: stackfork-guest %s -boot-inputs DIR ROOT STATE_DIR\n", command)
			os.Exit(2)
		}
		run := createStatus
		if command == "read-status" {
			run = readStatus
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
	switch command {
	case "probe", "cycle", "repeat", "handoff", "rehearse-loss", "recover", "resume", "verify-checkpoint", "cancel-checkpoint":
		var autoIdle, recoverable, readURL bool
		var after uint32
		var checkpoint string
		if command == "repeat" || command == "handoff" {
			check.BoolVar(&recoverable, "recoverable", false, "print a recovery receipt at the second sleep")
		}
		if command == "handoff" {
			check.Func("checkpoint-after", "detach after this many renewed sessions", func(value string) error {
				n, err := strconv.ParseUint(value, 10, 32)
				if err != nil || n < 2 || after != 0 {
					return flag.ErrHelp
				}
				after = uint32(n)
				return nil
			})
			check.BoolVar(&readURL, "read-url", false, "keep one read URL across idle shutdowns")
		}
		if command == "repeat" {
			check.BoolVar(&autoIdle, "auto-idle", false, "expire an unused warm read after a second")
		}
		if check.Parse(os.Args[2:]) != nil || kernel == "" || check.NArg() != 2 || (after != 0 && (!readURL || recoverable)) {
			if command == "repeat" {
				fmt.Fprintln(os.Stderr, "usage: stackfork-guest repeat [-auto-idle] [-recoverable] -boot-inputs DIR ROOT STATE_DIR")
			} else if command == "handoff" {
				fmt.Fprintln(os.Stderr, "usage: stackfork-guest handoff [-recoverable] [-read-url [-checkpoint-after N]] -boot-inputs DIR ROOT STATE_DIR")
			} else {
				fmt.Fprintln(os.Stderr, "usage: stackfork-guest probe|cycle|rehearse-loss|recover|resume|verify-checkpoint|cancel-checkpoint -boot-inputs DIR ROOT STATE_DIR")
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
			if recoverable {
				run = func(ctx context.Context, root, base, bundle, kernel string, out io.Writer) error {
					return apple.RecoverablePrepared(ctx, root, base, bundle, kernel, out, autoIdle)
				}
			} else if autoIdle {
				run = apple.RepeatIdlePrepared
			}
		case "rehearse-loss":
			run, limit = apple.RehearseLoss, 45*time.Second
		case "handoff", "recover", "resume", "verify-checkpoint", "cancel-checkpoint":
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
					return apple.RecoverPrepared(ctx, root, base, bundle, kernel, out, entry)
				}
				if command == "verify-checkpoint" {
					return apple.VerifyCheckpoint(ctx, root, base, bundle, kernel, entry)
				}
				if command == "cancel-checkpoint" {
					return apple.CancelCheckpoint(ctx, root, base, bundle, kernel, entry)
				}
				if command == "resume" {
					return apple.ResumePrepared(ctx, root, base, bundle, kernel, out, entry)
				}
				checkpoint, err = apple.HandoffPrepared(ctx, root, base, bundle, kernel, out, entry, apple.HandoffOptions{Recoverable: recoverable, ReadURL: readURL, CheckpointAfter: after})
				return err
			}
		}
		ctx, cancel := context.WithTimeout(ctx, limit)
		if err == nil {
			err = run(ctx, check.Arg(0), check.Arg(1), filepath.Dir(exe), kernel, os.Stdout)
		}
		cancel()
		stop()
		if errors.Is(err, apple.ErrHandoff) {
			fmt.Fprintln(os.Stderr, "guest handoff refused")
			os.Exit(1)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "guest probe failed")
			os.Exit(1)
		}
		if command == "verify-checkpoint" {
			if _, err := fmt.Println("checkpoint verified"); err != nil {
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
	err := runStatus(apple.CreateStatus, root, base, kernel)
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
	if err := runStatus(apple.ReadStatus, root, base, kernel); err != nil {
		fmt.Fprintln(os.Stderr, "status record not verified")
		return 1
	}
	if _, err := fmt.Println("status record verified"); err != nil {
		fmt.Fprintln(os.Stderr, "status record verified, but the result was not printed")
		return 1
	}
	return 0
}

// runStatus passes the record from stdin to one operation of this bundle.
// The deadline covers only that work. The signals are back to normal on
// return, so that they can end a write to a full or closed pipe.
func runStatus(run func(ctx context.Context, root, base, bundle, kernel, entry string) error, root, base, kernel string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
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
