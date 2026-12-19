package main

import (
	"os"
	"syscall"
)

const probeFD = 100
const badReadyPipe = 78

// bootstrap runs inside the job's root and cgroup with its final identity.
// It can only replace itself with the same trusted, read-only program.
func bootstrap(mode string) {
	if os.Getpid() != 1 || os.Getppid() != 0 || os.Getuid() != 1001 || os.Getgid() != 1001 {
		panic("unexpected bootstrap identity")
	}
	dropCapabilities()
	for fd := 0; fd < 3; fd++ {
		var st syscall.Stat_t
		check(syscall.Fstat(fd, &st))
		if st.Mode&syscall.S_IFMT != syscall.S_IFCHR || st.Rdev != 0x103 { // Linux /dev/null, major 1 minor 3
			panic("unexpected standard descriptor")
		}
	}
	if !readyPipe(3) {
		os.Exit(badReadyPipe)
	}
	if mode == "exit" {
		// Simulate a descriptor opened without O_CLOEXEC by the bootstrap.
		check(syscall.Dup3(3, probeFD, 0))
	}
	// Preserve runtime descriptors until exec. Only standard streams
	// and the readiness pipe may cross the boundary.
	const (
		closeRange        = 436
		closeRangeCloexec = 1 << 2
	)
	if _, _, errno := syscall.Syscall(closeRange, 4, 0xffffffff, closeRangeCloexec); errno != 0 {
		panic(errno)
	}
	restrictFixture()
	check(syscall.Exec("/init", []string{"/init", "fixture", mode}, []string{"GOMAXPROCS=1"}))
}

func readyPipe(fd int) bool {
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
		return false
	}
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
	return errno == 0 && flags&syscall.O_ACCMODE == syscall.O_WRONLY
}

func assertBootstrap(mode string) {
	assertEmptyBounds()
	const (
		getSeccomp = 21
		filterMode = 2
	)
	if result, _, errno := syscall.Syscall(syscall.SYS_PRCTL, getSeccomp, 0, 0); errno != 0 || result != filterMode {
		panic("missing policy at fixture entry")
	}
	if !readyPipe(3) {
		panic("readiness pipe lost on exec")
	}
	if mode == "exit" {
		var st syscall.Stat_t
		if syscall.Fstat(probeFD, &st) != syscall.EBADF {
			panic("unexpected inherited descriptor")
		}
	}
}
