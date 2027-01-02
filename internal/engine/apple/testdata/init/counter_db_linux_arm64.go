package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/pgtrial"
)

// Stay in the namespace init. Only this process can report a clean stop
// to the supervisor, independently of the count sent to the application.
func runCounterDatabase(operation string) {
	if !prepareDatabasePipes() {
		os.Exit(badReadyPipe)
	}
	restrictFixture(counterDB)
	assertBootstrap(counterDB)
	checkPrivateNull(true)
	checkSecret(false)
	checkSessionDir()

	// The current package mounts are noexec. Refuse the session before
	// starting a process unless both pinned programs can run.
	const bin = "/usr/lib/postgresql/17/bin/"
	checkPostgresMapping(bin+"postgres", true)
	checkPostgresMapping(bin+"psql", true)
	launch := func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name != bin+"postgres" && name != bin+"psql" {
			panic("unexpected counter program")
		}
		return exec.CommandContext(ctx, name, args...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Second)
	defer cancel()
	check(serveCounterDatabase(ctx, pgtrial.NewProcesses(launch), operation, "/"))
}

func prepareDatabasePipes() bool {
	if !distinctPipes(syscall.O_WRONLY, syscall.O_RDONLY, syscall.O_WRONLY) {
		return false
	}
	// Neither postgres nor psql should hold any of the job pipes open.
	closeOnExecFrom(3)
	return syscall.SetNonblock(4, true) == nil && syscall.SetNonblock(5, true) == nil
}

func serveCounterDatabase(ctx context.Context, server pgtrial.Runtime, operation, root string) error {
	if operation != "create" && operation != "open" {
		return syscall.EINVAL
	}
	if err := counterStopped(root); err != nil {
		return err
	}
	requests := os.NewFile(4, "counter requests")
	replies := os.NewFile(5, "counter replies")
	if err := pgtrial.ServeVisitPipes(ctx, server, operation == "create", requests, replies); err != nil {
		return err
	}
	if err := counterStopped(root); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := syscall.Write(3, []byte{1})
	if err != nil {
		return err
	}
	if n != 1 {
		return syscall.EIO
	}
	return nil
}

func counterStopped(root string) error {
	// Do not wait indefinitely for an orphan. PID 1 will retire the
	// whole job on failure. The ordinary fixture policy denies wait4.
	if _, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); err != syscall.ECHILD {
		return syscall.EBUSY
	}
	for _, path := range []string{sessionSocket, pendingSocket, sessionSocket + ".lock", "/data/cluster/postmaster.pid"} {
		if _, err := os.Lstat(filepath.Join(root, path)); !os.IsNotExist(err) {
			return syscall.EBUSY
		}
	}
	return nil
}
