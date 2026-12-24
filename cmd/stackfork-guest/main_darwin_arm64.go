//go:build enginevm

// Command stackfork-guest checks or probes a disposable checkout for the Apple VM trial.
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
	probe := len(os.Args) > 1 && (os.Args[1] == "probe" || os.Args[1] == "cycle" || os.Args[1] == "repeat" || os.Args[1] == "handoff" || os.Args[1] == "rehearse-loss" || os.Args[1] == "recover" || os.Args[1] == "resume")
	if probe {
		var autoIdle, recoverable, readURL bool
		var after uint32
		var checkpoint string
		if os.Args[1] == "repeat" || os.Args[1] == "handoff" {
			check.BoolVar(&recoverable, "recoverable", false, "print a recovery receipt at the second sleep")
		}
		if os.Args[1] == "handoff" {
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
		if os.Args[1] == "repeat" {
			check.BoolVar(&autoIdle, "auto-idle", false, "expire an unused warm read after a second")
		}
		if check.Parse(os.Args[2:]) != nil || kernel == "" || check.NArg() != 2 || (after != 0 && (!readURL || recoverable)) {
			if os.Args[1] == "repeat" {
				fmt.Fprintln(os.Stderr, "usage: stackfork-guest repeat [-auto-idle] [-recoverable] -boot-inputs DIR ROOT STATE_DIR")
			} else if os.Args[1] == "handoff" {
				fmt.Fprintln(os.Stderr, "usage: stackfork-guest handoff [-recoverable] [-read-url [-checkpoint-after N]] -boot-inputs DIR ROOT STATE_DIR")
			} else {
				fmt.Fprintln(os.Stderr, "usage: stackfork-guest probe|cycle|rehearse-loss|recover|resume -boot-inputs DIR ROOT STATE_DIR")
			}
			os.Exit(2)
		}
		exe, err := os.Executable()
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
		run, limit := apple.ProbePrepared, 20*time.Second
		switch os.Args[1] {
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
		case "handoff", "recover", "resume":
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
				if os.Args[1] == "recover" {
					return apple.RecoverPrepared(ctx, root, base, bundle, kernel, out, entry)
				}
				if os.Args[1] == "resume" {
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
		if checkpoint != "" {
			if _, err := fmt.Println("checkpoint", checkpoint); err != nil {
				os.Exit(1)
			}
			return
		}
		fmt.Println("stopped")
		return
	}
	if len(os.Args) < 2 || os.Args[1] != "check" || check.Parse(os.Args[2:]) != nil || check.NArg() != 2 {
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
