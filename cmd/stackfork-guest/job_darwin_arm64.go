//go:build enginevm

package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple"
	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
)

const jobUsage = "usage: stackfork-guest serve-job-owned -boot-inputs DIR ENDPOINT_DIR\n" +
	"       stackfork-guest serve-hello-owned -boot-inputs DIR -blobs DIR ENDPOINT_DIR\n" +
	"       stackfork-guest check-job-inputs [-boot-inputs DIR]\n"

// runJob runs a command of the job build and returns the exit code. valid is
// false after an unknown option. blobs is empty for every command but hello.
func runJob(command string, valid bool, kernel, blobs string, args []string) int {
	switch {
	case valid && command == "serve-job-owned" && kernel != "" && len(args) == 1:
		return serveOwned(func(ctx context.Context, bundle string, out io.Writer, handoff net.Conn) error {
			return apple.ServeJob(ctx, bundle, kernel, args[0], out, handoff)
		})
	case valid && command == helloCommand && kernel != "" && blobs != "" && len(args) == 1:
		return serveOwned(func(ctx context.Context, bundle string, out io.Writer, handoff net.Conn) error {
			return apple.ServeHello(ctx, bundle, kernel, blobs, args[0], out, handoff)
		})
	case valid && command == "check-job-inputs" && len(args) == 0:
		return checkJobInputs(kernel)
	}
	_ = writeBounded(context.Background(), os.Stderr, jobUsage)
	return 2
}

func checkJobInputs(kernel string) int {
	exe, err := os.Executable()
	if err != nil || apple.CheckJobBundle(filepath.Dir(exe), kernel) != nil {
		_ = writeBounded(context.Background(), os.Stderr, "invalid job trial inputs\n")
		return 1
	}
	verified := "verified local job files\n"
	if kernel != "" {
		verified = "verified job boot inputs\n"
	}
	if writeBounded(context.Background(), os.Stdout, verified) != nil {
		return 1
	}
	return 0
}

// serveOwned serves one approved image for a caller that may die. The socket's
// URL on stdout is the only output before the last line. No message includes a
// path, a request or any output of the job.
func serveOwned(serve func(ctx context.Context, bundle string, out io.Writer, handoff net.Conn) error) int {
	ctx, cancel := ownerContext()
	defer cancel()
	handoff, handoffErr := handoffConn()
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGPIPE)
	defer stop()
	exe, err := os.Executable()
	if err = errors.Join(err, handoffErr); err == nil {
		err = serve(ctx, filepath.Dir(exe), boundedOutput{ctx, os.Stdout}, handoff)
	}
	if err != nil {
		message := "guest job not served\n"
		// The reason counts only if nothing else failed.
		if errors.Is(err, dockerapi.ErrWithdrawn) && ctx.Err() == nil {
			message = apple.JobUnused + "\n"
		}
		_ = writeBounded(context.Background(), os.Stderr, message)
		return 1
	}
	if writeBounded(context.Background(), os.Stdout, apple.JobDelivered+"\n") != nil {
		return 1
	}
	return 0
}

// handoffPipe is the inherited connection on which the caller takes over the
// identities of the files. Only serve-job-owned and serve-hello-owned use it.
const handoffPipe = 4

// handoffConn fails if descriptor 4 is not a socket. Call it right after
// ownerContext, before any other file can get the number.
func handoffConn() (net.Conn, error) {
	var info syscall.Stat_t
	if err := syscall.Fstat(handoffPipe, &info); err != nil || info.Mode&syscall.S_IFMT != syscall.S_IFSOCK {
		return nil, errors.New("no handoff connection")
	}
	file := os.NewFile(handoffPipe, "handoff")
	defer file.Close()
	return net.FileConn(file) // It closes on exec.
}
