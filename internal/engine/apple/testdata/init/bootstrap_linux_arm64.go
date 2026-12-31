package main

import (
	"os"
	"syscall"
)

const probeFD = 100
const badReadyPipe = 78

// bootstrap runs inside the job's root and cgroup with its final identity.
// Only the dedicated pipe job can enter the pinned application. The one-shot
// jobs are the only ones that get pipes as their standard output and error.
func bootstrap(mode string) {
	if os.Getpid() != 1 || os.Getppid() != 0 || os.Getuid() != 1001 || os.Getgid() != 1001 {
		panic("unexpected bootstrap identity")
	}
	dropCapabilities()
	version := mode == "postgres:version"
	nullFiles := 3
	if mode == "job" || mode == "hello" || version {
		nullFiles = 1
		assertOutputPipes()
	}
	for fd := 0; fd < nullFiles; fd++ {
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
	// Only the pinned jobs receive three request and response pairs.
	firstUnused := uintptr(4)
	api := mode == "api" || mode == "api:peer" || mode == "api:create" || mode == "api:partial" || mode == "api:resume" || mode == "api:restore"
	status := mode == "status:create" || mode == "status:resume" || mode == "status:restore"
	if api || status {
		assertProbePipes()
		firstUnused = 10
	}
	if mode == "hello" || version {
		// This program doesn't know the readiness pipe. Its exec closes it.
		firstUnused = 3
	}
	const (
		closeRange        = 436
		closeRangeCloexec = 1 << 2
	)
	if _, _, errno := syscall.Syscall(closeRange, firstUnused, 0xffffffff, closeRangeCloexec); errno != 0 {
		panic(errno)
	}
	// The disk trial exercises these filters on the guest kernel. No
	// package is mounted or executed by a policy check.
	var profile string
	switch mode {
	case "pg-check-ordinary":
		profile = "graceful"
	case "pg-check-version":
		profile = "postgres:version"
	case "pg-check-suffix":
		profile = "pg-a-create:extra"
	}
	if profile != "" {
		restrictFixture(profile)
		assertSharedMemoryDenied()
		_, err := syscall.Write(3, []byte{1})
		check(err)
		os.Exit(0)
	}
	restrictFixture(mode)
	if version {
		runPostgresVersion()
		panic("version exec returned")
	}
	if mode == "job" {
		check(syscall.Exec("/job", []string{"/job"}, []string{"GOMAXPROCS=1"}))
		panic("job exec returned")
	}
	if mode == "hello" {
		// The approved image config has this command and environment.
		check(syscall.Exec("/hello", []string{"/hello"}, []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}))
		panic("hello exec returned")
	}
	if status {
		check(syscall.Exec("/status", []string{"/status", mode}, []string{"GOMAXPROCS=1"}))
		panic("status exec returned")
	}
	if api {
		args := []string{"/api"}
		if mode != "api" {
			args = append(args, mode)
		}
		check(syscall.Exec("/api", args, []string{"GOMAXPROCS=1"}))
		panic("API exec returned")
	}
	check(syscall.Exec("/init", []string{"/init", "fixture", mode}, []string{"GOMAXPROCS=1"}))
}

func assertProbePipes() {
	if !pipeEnd(4, syscall.O_RDONLY) || !pipeEnd(5, syscall.O_WRONLY) ||
		!pipeEnd(6, syscall.O_RDONLY) || !pipeEnd(7, syscall.O_WRONLY) ||
		!pipeEnd(8, syscall.O_RDONLY) || !pipeEnd(9, syscall.O_WRONLY) {
		panic("invalid API pipes")
	}
}

// Each output pipe is separate from the other and from the readiness pipe.
func assertOutputPipes() {
	var pipes [3]syscall.Stat_t
	for i := range pipes {
		if !pipeEnd(i+1, syscall.O_WRONLY) {
			panic("invalid output pipe")
		}
		check(syscall.Fstat(i+1, &pipes[i]))
	}
	if pipes[0].Ino == pipes[1].Ino || pipes[0].Ino == pipes[2].Ino || pipes[1].Ino == pipes[2].Ino {
		panic("shared output pipe")
	}
}

func readyPipe(fd int) bool { return pipeEnd(fd, syscall.O_WRONLY) }

func pipeEnd(fd int, direction uintptr) bool {
	var st syscall.Stat_t
	if syscall.Fstat(fd, &st) != nil || st.Mode&syscall.S_IFMT != syscall.S_IFIFO {
		return false
	}
	flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
	return errno == 0 && flags&syscall.O_ACCMODE == direction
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
