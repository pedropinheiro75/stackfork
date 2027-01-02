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
		for _, name := range []string{"fixture", counterApp, counterDB, counterDB + ":extra", "version", "pg-setup", "pg-setup:extra", "pg-session", "pg-session:extra", "postgres:initdb", "postgres:initdb:extra", "pg-a-create", "pg-b-reopen", "pg-a-create:extra"} {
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
	database := mode == counterDB
	server := mode == "postgres:initdb" || database
	want := syscall.EPERM
	if server || mode == "pg-setup" || mode == "pg-session" {
		want = syscall.ECHILD
	}
	if _, err := syscall.Wait4(-1, nil, 0, nil); err != want {
		t.Errorf("wait4: %v, want %v", err, want)
	}
	for _, flags := range []int{syscall.WNOHANG, syscall.WUNTRACED, 1<<32 | syscall.WNOHANG} {
		want := syscall.EPERM
		if database && flags == syscall.WNOHANG {
			want = syscall.ECHILD
		}
		if _, err := syscall.Wait4(-1, nil, flags, nil); err != want {
			t.Errorf("wait4 flags %x: %v, want %v", flags, err, want)
		}
	}
	want = syscall.EPERM
	if mode == "pg-session" || database {
		want = syscall.ECHILD
	}
	if _, _, errno := syscall.Syscall6(syscall.SYS_WAITID, 1, uintptr(os.Getpid()), 0, syscall.WEXITED|syscall.WNOWAIT, 0, 0); errno != want {
		t.Errorf("waitid: %v, want %v", errno, want)
	}
	const waitFlags = syscall.WEXITED | syscall.WNOWAIT
	for _, args := range [][2]uintptr{{0, waitFlags}, {1<<32 | 1, waitFlags}, {1, syscall.WEXITED}, {1, 1<<32 | waitFlags}} {
		if _, _, errno := syscall.Syscall6(syscall.SYS_WAITID, args[0], uintptr(os.Getpid()), 0, args[1], 0, 0); errno != syscall.EPERM {
			t.Errorf("waitid %v: %v", args, errno)
		}
	}
	checkSocketPolicy(t, mode)
	checkServerPolicy(t, database)
	want = syscall.EPERM
	if server {
		want = syscall.ENOSYS
	}
	if _, _, errno := syscall.Syscall(clone3, 0, 0, 0); errno != want {
		t.Errorf("clone3: %v, want %v", errno, want)
	}
	// A zero mask size and an invalid timer address fail before any
	// signal state changes. Only the two server profiles should reach the kernel.
	for _, flags := range []uintptr{0, syscall.O_NONBLOCK | syscall.O_CLOEXEC, 1<<32 | syscall.O_NONBLOCK | syscall.O_CLOEXEC} {
		want := syscall.EPERM
		if server && flags == syscall.O_NONBLOCK|syscall.O_CLOEXEC {
			want = syscall.EINVAL
		}
		if _, _, errno := syscall.Syscall6(syscall.SYS_SIGNALFD4, ^uintptr(0), 0, 0, flags, 0, 0); errno != want {
			t.Errorf("signalfd4 flags %x: %v, want %v", flags, errno, want)
		}
	}
	for _, timer := range []uintptr{0, 1, 1 << 32} {
		want := syscall.EPERM
		if server && timer == 0 {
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
	if !server && profile != "pg-a-create" && profile != "pg-b-reopen" {
		denied(syscall.SYS_SHMGET, 0, segmentFlags)
		denied(syscall.SYS_SHMAT, 0, 0)
		denied(syscall.SYS_SHMDT, 0, 0)
		denied(syscall.SYS_SHMCTL, 0, 0)
	}
	// PostgreSQL checks the executable before it handles --version.
	for _, mode := range []uint32{4, 1} { // R_OK, X_OK
		err := syscall.Access(path, mode)
		if (version || server) && err != nil || !(version || server) && err != syscall.EPERM {
			t.Errorf("access mode %d: %v", mode, err)
		}
	}
	const faccessat2 = 439
	if _, _, errno := syscall.Syscall6(faccessat2, 0, 0, 0, 0, 0, 0); errno != syscall.EPERM {
		t.Errorf("faccessat2: %v", errno)
	}
}

func checkServerPolicy(t *testing.T, database bool) {
	t.Helper()
	// Each profile runs in its own child without a private process group.
	// Only the database child can start a new session.
	sid, err := syscall.Setsid()
	if database && (err != nil || sid != os.Getpid()) || !database && err != syscall.EPERM {
		t.Errorf("setsid: %d, %v", sid, err)
	}
	// An oversized sigset fails before the kernel can wait or change a mask.
	const badSize = 1024
	for _, call := range [][5]uintptr{
		{syscall.SYS_RT_SIGPENDING, 0, badSize},
		{syscall.SYS_RT_SIGTIMEDWAIT, 0, 0, 0, badSize},
		{syscall.SYS_RT_SIGSUSPEND, 0, badSize},
	} {
		want := syscall.EPERM
		if database && call[0] != syscall.SYS_RT_SIGSUSPEND {
			want = syscall.EINVAL
		}
		if _, _, errno := syscall.Syscall6(call[0], call[1], call[2], call[3], call[4], 0, 0); errno != want {
			t.Errorf("signal syscall %d: %v, want %v", call[0], errno, want)
		}
	}
	// Invalid fds and signal numbers leave the child process unchanged.
	for _, flags := range []uintptr{0, 2, 1<<32 | 2} {
		want := syscall.EPERM
		if database && flags == 2 {
			want = syscall.EBADF
		}
		if _, _, errno := syscall.Syscall6(syscall.SYS_SYNC_FILE_RANGE, ^uintptr(0), 0, 0, flags, 0, 0); errno != want {
			t.Errorf("writeback %x: %v, want %v", flags, errno, want)
		}
	}
	for _, option := range []uintptr{syscall.PR_SET_PDEATHSIG, 1<<32 | syscall.PR_SET_PDEATHSIG, syscall.PR_GET_DUMPABLE} {
		want := syscall.EPERM
		if database && option == syscall.PR_SET_PDEATHSIG {
			want = syscall.EINVAL
		}
		if _, _, errno := syscall.Syscall(syscall.SYS_PRCTL, option, ^uintptr(0), 0); errno != want {
			t.Errorf("prctl %x: %v, want %v", option, errno, want)
		}
	}
}

func checkSocketPolicy(t *testing.T, mode string) {
	database := mode == counterDB
	session := mode == "pg-session" || database
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_UNIX, sessionStream, 0)
	if err == nil {
		defer syscall.Close(fd)
	}
	if session && err != nil || !session && err != syscall.EPERM {
		t.Errorf("session stream: %v", err)
	}
	for _, flags := range []int{0, syscall.SOCK_CLOEXEC} {
		sock, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|flags, 0)
		if err == nil {
			syscall.Close(sock)
		}
		if database && err != nil || !database && err != syscall.EPERM {
			t.Errorf("blocking stream %x: %v", flags, err)
		}
	}
	for _, args := range [][3]uintptr{
		{syscall.AF_INET, sessionStream, 0},
		{syscall.AF_INET6, sessionStream, 0},
		{afVsock, sessionStream, 0},
		{syscall.AF_UNIX, syscall.SOCK_DGRAM | sessionFlags, 0},
		{syscall.AF_UNIX, syscall.SOCK_DGRAM, 0},
		{syscall.AF_UNIX, syscall.SOCK_STREAM | syscall.SOCK_NONBLOCK, 0},
		{syscall.AF_INET, syscall.SOCK_STREAM, 0},
		{syscall.AF_INET6, syscall.SOCK_STREAM, 0},
		{afVsock, syscall.SOCK_STREAM, 0},
		{syscall.AF_UNIX, sessionStream, 1},
		{1<<32 | syscall.AF_UNIX, sessionStream, 0},
		{syscall.AF_UNIX, 1<<32 | sessionStream, 0},
		{syscall.AF_UNIX, sessionStream, 1 << 32},
	} {
		if _, _, errno := syscall.Syscall(syscall.SYS_SOCKET, args[0], args[1], args[2]); errno != syscall.EPERM {
			t.Errorf("socket %v: %v", args, errno)
		}
	}
	if pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0); err != syscall.EPERM {
		if err == nil {
			syscall.Close(pair[0])
			syscall.Close(pair[1])
		}
		t.Errorf("socketpair: %v", err)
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
	probe(syscall.SYS_ACCEPT4, 0, 0, 0, database)
	probe(syscall.SYS_ACCEPT4, 0, 0, syscall.SOCK_CLOEXEC, database)
	probe(syscall.SYS_ACCEPT4, 0, 0, syscall.SOCK_NONBLOCK, false)
	probe(syscall.SYS_GETSOCKOPT, syscall.SOL_SOCKET, syscall.SO_ERROR, 0, database)
	for _, nr := range []uintptr{syscall.SYS_ACCEPT, syscall.SYS_GETSOCKNAME, syscall.SYS_GETPEERNAME, syscall.SYS_SENDTO, syscall.SYS_RECVFROM} {
		probe(nr, 0, 0, 0, database)
	}
	probe(syscall.SYS_ACCEPT4, 0, 0, 1<<32|sessionFlags, false)
	probe(syscall.SYS_GETSOCKOPT, syscall.SOL_SOCKET, syscall.SO_PEERCRED, 0, true)
	probe(syscall.SYS_GETSOCKOPT, 0, syscall.SO_PEERCRED, 0, false)
	probe(syscall.SYS_GETSOCKOPT, 1<<32|syscall.SOL_SOCKET, syscall.SO_PEERCRED, 0, false)
	probe(syscall.SYS_GETSOCKOPT, syscall.SOL_SOCKET, 1<<32|syscall.SO_PEERCRED, 0, false)
}
