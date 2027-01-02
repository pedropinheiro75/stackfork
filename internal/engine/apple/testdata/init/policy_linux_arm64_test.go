package main

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
)

// Seccomp applies to every thread. Keep each profile in a separate process.
func TestVersionPermissions(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profile := os.Getenv("STACKFORK_TEST_SECCOMP")
	if profile == "" {
		for _, name := range []string{"fixture", counterApp, counterDB, "version", "pg-setup", "pg-setup:extra", "pg-session", "pg-session:extra", "postgres:initdb", "postgres:initdb:extra", "pg-a-create", "pg-b-reopen", "pg-a-create:extra"} {
			child := exec.CommandContext(t.Context(), path, "-test.run=^TestVersionPermissions$")
			child.Env = []string{"STACKFORK_TEST_SECCOMP=" + name}
			if out, err := child.CombinedOutput(); err != nil {
				t.Errorf("%s: %v\n%s", name, err, out)
			}
		}
		return
	}

	if _, _, errno := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, syscall.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0, 0); errno != 0 {
		t.Fatal(errno)
	}
	version := profile == "version"
	mode := profile
	if version {
		mode = "postgres:version"
	}
	restrictFixture(mode)
	initdb := mode == "postgres:initdb"
	want := syscall.EPERM
	if initdb || mode == "pg-setup" || mode == "pg-session" {
		want = syscall.ECHILD
	}
	if _, err := syscall.Wait4(-1, nil, 0, nil); err != want {
		t.Errorf("wait4: %v, want %v", err, want)
	}
	if _, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); err != syscall.EPERM {
		t.Errorf("wait4 with flags: %v", err)
	}
	want = syscall.EPERM
	if mode == "pg-session" {
		want = syscall.ECHILD
	}
	if _, _, errno := syscall.Syscall6(syscall.SYS_WAITID, 1, uintptr(os.Getpid()), 0, syscall.WEXITED|syscall.WNOWAIT, 0, 0); errno != want {
		t.Errorf("waitid: %v, want %v", errno, want)
	}
	checkSocketPolicy(t, mode == "pg-session")
	want = syscall.EPERM
	if initdb {
		want = syscall.ENOSYS
	}
	if _, _, errno := syscall.Syscall(clone3, 0, 0, 0); errno != want {
		t.Errorf("clone3: %v, want %v", errno, want)
	}
	// A zero mask size and an invalid timer address fail before any
	// signal state changes. Only initdb should reach those kernel checks.
	for _, flags := range []uintptr{0, syscall.O_NONBLOCK | syscall.O_CLOEXEC, 1<<32 | syscall.O_NONBLOCK | syscall.O_CLOEXEC} {
		want := syscall.EPERM
		if initdb && flags == syscall.O_NONBLOCK|syscall.O_CLOEXEC {
			want = syscall.EINVAL
		}
		if _, _, errno := syscall.Syscall6(syscall.SYS_SIGNALFD4, ^uintptr(0), 0, 0, flags, 0, 0); errno != want {
			t.Errorf("signalfd4 flags %x: %v, want %v", flags, errno, want)
		}
	}
	for _, timer := range []uintptr{0, 1, 1 << 32} {
		want := syscall.EPERM
		if initdb && timer == 0 {
			want = syscall.EFAULT
		}
		if _, _, errno := syscall.Syscall(syscall.SYS_SETITIMER, timer, ^uintptr(0), 0); errno != want {
			t.Errorf("setitimer %d: %v, want %v", timer, errno, want)
		}
	}
	// Invalid arguments keep these calls harmless even if the filter regresses.
	denied := func(nr, arg, flags uintptr) {
		t.Helper()
		if _, _, errno := syscall.Syscall(nr, ^uintptr(0), arg, flags); errno != syscall.EPERM {
			t.Errorf("syscall %d with %x, %x: %v", nr, arg, flags, errno)
		}
	}
	denied(syscall.SYS_SHMGET, 0, 0)
	denied(syscall.SYS_SHMAT, 0, 0100000) // SHM_EXEC
	denied(syscall.SYS_SHMAT, 0, 1<<32)
	denied(syscall.SYS_SHMCTL, 1, 0)
	denied(syscall.SYS_SHMCTL, 1<<32, 0)
	if !initdb && profile != "pg-a-create" && profile != "pg-b-reopen" {
		denied(syscall.SYS_SHMGET, 0, segmentFlags)
		denied(syscall.SYS_SHMAT, 0, 0)
		denied(syscall.SYS_SHMDT, 0, 0)
		denied(syscall.SYS_SHMCTL, 0, 0)
	}
	// PostgreSQL checks the executable before it handles --version.
	for _, mode := range []uint32{4, 1} { // R_OK, X_OK
		err := syscall.Access(path, mode)
		if (version || initdb) && err != nil || !(version || initdb) && err != syscall.EPERM {
			t.Errorf("access mode %d: %v", mode, err)
		}
	}
	const faccessat2 = 439
	if _, _, errno := syscall.Syscall6(faccessat2, 0, 0, 0, 0, 0, 0); errno != syscall.EPERM {
		t.Errorf("faccessat2: %v", errno)
	}
}

func checkSocketPolicy(t *testing.T, session bool) {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_UNIX, sessionStream, 0)
	if err == nil {
		defer syscall.Close(fd)
	}
	if session && err != nil || !session && err != syscall.EPERM {
		t.Errorf("session stream: %v", err)
	}
	for _, args := range [][3]uintptr{
		{syscall.AF_INET, sessionStream, 0},
		{syscall.AF_INET6, sessionStream, 0},
		{afVsock, sessionStream, 0},
		{syscall.AF_UNIX, syscall.SOCK_DGRAM | sessionFlags, 0},
		{syscall.AF_UNIX, syscall.SOCK_STREAM, 0},
		{syscall.AF_UNIX, sessionStream, 1},
		{1<<32 | syscall.AF_UNIX, sessionStream, 0},
		{syscall.AF_UNIX, 1<<32 | sessionStream, 0},
		{syscall.AF_UNIX, sessionStream, 1 << 32},
	} {
		if _, _, errno := syscall.Syscall(syscall.SYS_SOCKET, args[0], args[1], args[2]); errno != syscall.EPERM {
			t.Errorf("socket %v: %v", args, errno)
		}
	}
	if _, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_TYPE); err != syscall.EPERM {
		t.Errorf("socket type: %v", err)
	}
	// With an invalid descriptor only an admitted call can reach EBADF.
	probe := func(nr, a, b, c uintptr, allowed bool) {
		t.Helper()
		want := syscall.EPERM
		if session && allowed {
			want = syscall.EBADF
		}
		if _, _, errno := syscall.Syscall6(nr, ^uintptr(0), a, b, c, 0, 0); errno != want {
			t.Errorf("syscall %d (%x %x %x): %v, want %v", nr, a, b, c, errno, want)
		}
	}
	probe(syscall.SYS_BIND, 0, 0, 0, true)
	probe(syscall.SYS_LISTEN, 1, 0, 0, true)
	probe(syscall.SYS_CONNECT, 0, 0, 0, true)
	probe(syscall.SYS_ACCEPT4, 0, 0, sessionFlags, true)
	probe(syscall.SYS_ACCEPT4, 0, 0, 0, false)
	probe(syscall.SYS_ACCEPT4, 0, 0, 1<<32|sessionFlags, false)
	probe(syscall.SYS_GETSOCKOPT, syscall.SOL_SOCKET, syscall.SO_PEERCRED, 0, true)
	probe(syscall.SYS_GETSOCKOPT, 0, syscall.SO_PEERCRED, 0, false)
	probe(syscall.SYS_GETSOCKOPT, 1<<32|syscall.SOL_SOCKET, syscall.SO_PEERCRED, 0, false)
	probe(syscall.SYS_GETSOCKOPT, syscall.SOL_SOCKET, 1<<32|syscall.SO_PEERCRED, 0, false)
}
