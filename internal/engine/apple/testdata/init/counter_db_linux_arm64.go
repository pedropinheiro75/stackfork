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
	check(counterMounts(syscall.Statfs))
	checkPostgresRuntime(counterDB)
	checkPrivateNull(true)
	checkSecret(false)
	checkSessionDir()
	checkPostgresVolume()
	checkPostgresMapping("/data/cluster/PG_VERSION", false)
	checkPostgresMapping(postgresBin+"psql", true)
	launch := func(ctx context.Context, name string, args ...string) *exec.Cmd {
		if name != postgresBin+"postgres" && name != postgresBin+"psql" {
			panic("unexpected counter program")
		}
		return exec.CommandContext(ctx, name, args...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Second)
	defer cancel()
	check(serveCounterDatabase(ctx, pgtrial.NewProcesses(launch), operation, "/"))
}

// Check the view inherited by the job before mapping any package file.
// A file mapping alone cannot check an empty /bin or detect a writable bind.
func counterMounts(statfs func(string, *syscall.Statfs_t) error) error {
	const readOnly = syscall.MS_RDONLY | syscall.MS_NODEV | syscall.MS_NOSUID
	const sealed = readOnly | syscall.MS_NOEXEC
	for _, dir := range []string{"/", "/bin", "/etc", "/usr", "/lib", "/usr/lib"} {
		var st syscall.Statfs_t
		if err := statfs(dir, &st); err != nil {
			return err
		}
		want := int64(sealed)
		if dir == "/" || dir == "/lib" || dir == "/usr/lib" {
			want = readOnly
		}
		if st.Flags&sealed != want {
			return syscall.EPERM
		}
	}
	return nil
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
	// whole job on failure.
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
