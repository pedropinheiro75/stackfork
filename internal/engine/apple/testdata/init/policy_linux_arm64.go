package main

import (
	"runtime"
	"syscall"
	"unsafe"
)

const (
	// Linux arm64 syscall numbers missing from package syscall.
	uringSetup    = 425
	uringEnter    = 426
	uringRegister = 427
	clone3        = 435
	pidfdGetfd    = 438
)

// Restrict the approved arm64 jobs. The Go runtime has already
// created threads by the time the bootstrap reaches main.
func restrictFixture(mode string) {
	version := mode == "postgres:version"
	database := mode == counterDB
	server := mode == "postgres:initdb" || database
	session := mode == "pg-session"
	owner, _ := postgresOwner(mode)
	const (
		setModeFilter  = 1
		syncThreads    = 1
		auditArchARM64 = 0xc00000b7
		killProcess    = 0x80000000
		deny           = 0x50000 | uint32(syscall.EPERM)
		allow          = 0x7fff0000
		load           = syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS
		equal          = syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K
		ret            = syscall.BPF_RET | syscall.BPF_K
	)
	rules := []syscall.SockFilter{
		{Code: load, K: 4}, // seccomp_data.arch
		{Code: equal, K: auditArchARM64, Jt: 1},
		{Code: ret, K: killProcess},
		{Code: load, K: 0}, // seccomp_data.nr
	}
	// The common clone forms match the Go runtime and ForkExec.
	// Read both halves of each checked argument on little-endian arm64. Never allow
	// clone3, which takes its flags through a pointer.
	const (
		thread = syscall.CLONE_VM | syscall.CLONE_FS | syscall.CLONE_FILES |
			syscall.CLONE_SIGHAND | syscall.CLONE_SYSVSEM | syscall.CLONE_THREAD
		child = syscall.CLONE_VM | syscall.CLONE_VFORK | uint32(syscall.SIGCHLD)
	)
	allowArg := func(nr, index uint32, choices ...uint32) {
		offset := 16 + index*8
		block := []syscall.SockFilter{
			{Code: load, K: offset + 4},
			{Code: equal, K: 0, Jt: 1},
			{Code: ret, K: deny},
			{Code: load, K: offset},
		}
		for _, value := range choices {
			block = append(block,
				syscall.SockFilter{Code: equal, K: value, Jf: 1},
				syscall.SockFilter{Code: ret, K: allow})
		}
		block = append(block, syscall.SockFilter{Code: ret, K: deny})
		rules = append(rules, syscall.SockFilter{Code: equal, K: nr, Jf: uint8(len(block))})
		rules = append(rules, block...)
	}
	if server {
		// glibc uses fork and posix_spawn for the shell and bootstrap server.
		// Report clone3 as unavailable so spawn falls back to checked flags.
		const fork = syscall.CLONE_CHILD_SETTID | syscall.CLONE_CHILD_CLEARTID | uint32(syscall.SIGCHLD)
		allowArg(syscall.SYS_CLONE, 0, thread, child, fork)
		// PostgreSQL uses a nonblocking signal descriptor for its latch
		// and ITIMER_REAL for SIGALRM.
		allowArg(syscall.SYS_SIGNALFD4, 3, syscall.O_NONBLOCK|syscall.O_CLOEXEC)
		allowArg(syscall.SYS_SETITIMER, 0, 0)
		rules = append(rules, syscall.SockFilter{Code: equal, K: clone3, Jf: 1},
			syscall.SockFilter{Code: ret, K: 0x50000 | uint32(syscall.ENOSYS)})
	} else if version || owner != "" {
		allowArg(syscall.SYS_CLONE, 0, thread)
	} else {
		allowArg(syscall.SYS_CLONE, 0, thread, child)
	}
	if database {
		// The server watches its parent and schedules WAL writeback.
		allowArg(syscall.SYS_PRCTL, 0, syscall.PR_GET_SECCOMP, syscall.PR_CAPBSET_READ, syscall.PR_SET_PDEATHSIG)
		allowArg(syscall.SYS_SYNC_FILE_RANGE, 3, 2) // SYNC_FILE_RANGE_WRITE on arm64
		allowArg(syscall.SYS_WAIT4, 2, 0, syscall.WNOHANG)
	} else {
		allowArg(syscall.SYS_PRCTL, 0, syscall.PR_GET_SECCOMP, syscall.PR_CAPBSET_READ)
		if server || mode == "pg-setup" || session {
			allowArg(syscall.SYS_WAIT4, 2, 0)
		}
	}
	if session || database {
		// Check the earlier arguments first, then let allowArg decide
		// the last one. No match returns to the syscall number.
		requireArg := func(nr, index, value uint32) {
			offset := 16 + index*8
			rules = append(rules,
				syscall.SockFilter{Code: equal, K: nr, Jf: 7},
				syscall.SockFilter{Code: load, K: offset + 4},
				syscall.SockFilter{Code: equal, K: 0, Jt: 1},
				syscall.SockFilter{Code: ret, K: deny},
				syscall.SockFilter{Code: load, K: offset},
				syscall.SockFilter{Code: equal, K: value, Jt: 1},
				syscall.SockFilter{Code: ret, K: deny},
				syscall.SockFilter{Code: load, K: 0})
		}
		requireArg(syscall.SYS_WAITID, 0, 1) // P_PID
		allowArg(syscall.SYS_WAITID, 3, syscall.WEXITED|syscall.WNOWAIT)
		requireArg(syscall.SYS_SOCKET, 0, syscall.AF_UNIX)
		requireArg(syscall.SYS_SOCKET, 2, 0)
		requireArg(syscall.SYS_GETSOCKOPT, 1, syscall.SOL_SOCKET)
		if database {
			// The pinned native programs also use blocking Unix streams.
			allowArg(syscall.SYS_SOCKET, 1, syscall.SOCK_STREAM, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, sessionStream)
			allowArg(syscall.SYS_GETSOCKOPT, 2, syscall.SO_PEERCRED, syscall.SO_ERROR)
			allowArg(syscall.SYS_ACCEPT4, 3, 0, syscall.SOCK_CLOEXEC, sessionFlags)
		} else {
			allowArg(syscall.SYS_SOCKET, 1, sessionStream)
			allowArg(syscall.SYS_GETSOCKOPT, 2, syscall.SO_PEERCRED)
			allowArg(syscall.SYS_ACCEPT4, 3, sessionFlags)
		}
	}
	if owner != "" || server {
		allowArg(syscall.SYS_SHMGET, 2, segmentFlags)
		allowArg(syscall.SYS_SHMAT, 2, 0)
		allowArg(syscall.SYS_SHMCTL, 1, 0) // IPC_RMID
	}

	calls := []uint32{
		// Runtime memory, scheduling, time and signals.
		syscall.SYS_BRK, syscall.SYS_MMAP, syscall.SYS_MUNMAP, syscall.SYS_MADVISE,
		syscall.SYS_MINCORE, syscall.SYS_MPROTECT, syscall.SYS_FUTEX, syscall.SYS_GETRANDOM,
		syscall.SYS_SCHED_YIELD, syscall.SYS_SCHED_GETAFFINITY, syscall.SYS_NANOSLEEP,
		syscall.SYS_CLOCK_GETTIME, syscall.SYS_SIGALTSTACK, syscall.SYS_RT_SIGRETURN,
		syscall.SYS_RT_SIGACTION, syscall.SYS_RT_SIGPROCMASK, syscall.SYS_TGKILL,
		// Process identity, namespace visibility probes and the built-in child.
		syscall.SYS_KILL, syscall.SYS_GETPID, syscall.SYS_GETPPID, syscall.SYS_GETTID,
		syscall.SYS_GETUID, syscall.SYS_GETGID, syscall.SYS_GETEUID, syscall.SYS_GETEGID,
		syscall.SYS_GETGROUPS, syscall.SYS_PRLIMIT64, syscall.SYS_EXECVE,
		syscall.SYS_EXIT, syscall.SYS_EXIT_GROUP,
		// Standard streams, the readiness pipe and Go's poller.
		syscall.SYS_READ, syscall.SYS_WRITE, syscall.SYS_CLOSE, syscall.SYS_FCNTL,
		syscall.SYS_PIPE2, syscall.SYS_DUP3, syscall.SYS_EVENTFD2,
		syscall.SYS_EPOLL_CREATE1, syscall.SYS_EPOLL_CTL, syscall.SYS_EPOLL_PWAIT,
		// Copy-up, scratch pressure and atomic replacement on the data volume.
		syscall.SYS_OPENAT, syscall.SYS_FSTATAT, syscall.SYS_FSTAT, syscall.SYS_STATFS,
		syscall.SYS_FSYNC, syscall.SYS_UNLINKAT, syscall.SYS_RENAMEAT,
	}
	if session || database {
		calls = append(calls, syscall.SYS_BIND, syscall.SYS_LISTEN, syscall.SYS_CONNECT)
	}
	if database {
		// The pinned server imports setsid. The client and libpq import
		// sigwait, and libpq also imports sigpending. Only the excluded
		// shell imports sigsuspend.
		calls = append(calls, syscall.SYS_ACCEPT, syscall.SYS_GETSOCKNAME, syscall.SYS_GETPEERNAME,
			syscall.SYS_SENDTO, syscall.SYS_RECVFROM, syscall.SYS_SETSID,
			syscall.SYS_RT_SIGPENDING, syscall.SYS_RT_SIGTIMEDWAIT)
	}
	if version || server {
		// PostgreSQL checks its own path before printing the version.
		// The loader reads libraries and glibc registers the initial thread.
		const rseq = 293
		calls = append(calls, syscall.SYS_FACCESSAT, syscall.SYS_PREAD64, syscall.SYS_LSEEK, syscall.SYS_READLINKAT,
			syscall.SYS_SET_TID_ADDRESS, syscall.SYS_SET_ROBUST_LIST, rseq)
	}
	if owner != "" || server {
		calls = append(calls, syscall.SYS_SHMDT)
	}
	if server {
		// Directory traversal, catalog creation, WAL writes and the final sync.
		calls = append(calls, syscall.SYS_GETCWD, syscall.SYS_CHDIR, syscall.SYS_GETDENTS64,
			syscall.SYS_MKDIRAT, syscall.SYS_FCHMODAT, syscall.SYS_FCHMOD, syscall.SYS_UMASK,
			syscall.SYS_FTRUNCATE, syscall.SYS_FDATASYNC, syscall.SYS_FALLOCATE, syscall.SYS_LINKAT,
			syscall.SYS_PWRITE64, syscall.SYS_PREADV, syscall.SYS_PWRITEV, syscall.SYS_READV, syscall.SYS_WRITEV,
			syscall.SYS_DUP, syscall.SYS_PPOLL, syscall.SYS_CLOCK_NANOSLEEP, syscall.SYS_GETTIMEOFDAY,
			syscall.SYS_GETRUSAGE, syscall.SYS_GETPGID)
	}
	for _, nr := range calls {
		rules = append(rules,
			syscall.SockFilter{Code: equal, K: nr, Jf: 1},
			syscall.SockFilter{Code: ret, K: allow})
	}
	rules = append(rules, syscall.SockFilter{Code: ret, K: deny})
	program := syscall.SockFprog{Len: uint16(len(rules)), Filter: &rules[0]}
	result, _, errno := syscall.Syscall(syscall.SYS_SECCOMP, setModeFilter, syncThreads, uintptr(unsafe.Pointer(&program)))
	runtime.KeepAlive(rules)
	if errno != 0 || result != 0 {
		// A positive result identifies a thread that could not sync.
		panic("failed to restrict fixture syscalls")
	}
	if owner != "" || server {
		assertSharedMemoryFlags()
	}
}

func assertSharedMemoryFlags() {
	// Invalid IDs, addresses and lengths cannot create or modify a segment.
	denySharedCall(syscall.SYS_SHMGET, 0, 0)
	denySharedCall(syscall.SYS_SHMGET, 0, 1<<32|segmentFlags)
	denySharedCall(syscall.SYS_SHMAT, 0, 0100000) // SHM_EXEC
	denySharedCall(syscall.SYS_SHMAT, 0, 1<<32)
	denySharedCall(syscall.SYS_SHMCTL, 1, 0)
	denySharedCall(syscall.SYS_SHMCTL, 1<<32, 0)
}

func denySharedCall(nr, arg, flags uintptr) {
	if _, _, errno := syscall.Syscall(nr, ^uintptr(0), arg, flags); errno != syscall.EPERM {
		panic("unexpected shared memory policy")
	}
}

// The diskless controls require denial even for the exact arguments
// allowed to owners. Keep this independent of the mode classifier.
func assertSharedMemoryDenied() {
	assertSharedMemoryFlags()
	denySharedCall(syscall.SYS_SHMGET, 0, segmentFlags)
	denySharedCall(syscall.SYS_SHMAT, 0, 0)
	denySharedCall(syscall.SYS_SHMDT, 0, 0)
	denySharedCall(syscall.SYS_SHMCTL, 0, 0)
}

func assertFixturePolicy() { assertPolicy("fixture") }

func assertPolicy(mode string) {
	server := mode == "postgres:initdb" || mode == counterDB
	var fs syscall.Statfs_t
	check(syscall.Statfs("/", &fs))
	const required = syscall.MS_NODEV | syscall.MS_NOSUID
	if fs.Flags&required != required {
		panic("unsafe fixture root")
	}
	// A harmless call outside the profile checks the default action.
	var uts syscall.Utsname
	if syscall.Uname(&uts) != syscall.EPERM {
		panic("unexpected default action")
	}
	for _, option := range []uintptr{syscall.PR_GET_DUMPABLE, syscall.PR_CAPBSET_DROP, 1<<32 | syscall.PR_GET_SECCOMP} {
		if _, _, errno := syscall.Syscall(syscall.SYS_PRCTL, option, 0, 0); errno != syscall.EPERM {
			panic("unexpected prctl policy")
		}
	}
	// CLONE_THREAD without CLONE_SIGHAND cannot create a thread. The
	// filter must reject it before the kernel checks the combination.
	if _, _, errno := syscall.Syscall6(syscall.SYS_CLONE, syscall.CLONE_THREAD, 0, 0, 0, 0, 0); errno != syscall.EPERM {
		panic("unexpected clone policy")
	}

	families := []int{syscall.AF_INET, syscall.AF_INET6, afVsock}
	if mode == counterDB {
		fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
		if err == nil {
			syscall.Close(fd)
		}
		if err != syscall.EPERM {
			panic("unexpected database datagram policy")
		}
	} else {
		families = append(families, syscall.AF_UNIX)
	}
	for _, family := range families {
		fd, err := syscall.Socket(family, syscall.SOCK_STREAM, 0)
		if err == nil {
			syscall.Close(fd)
		}
		if err != syscall.EPERM {
			panic("unexpected fixture socket policy")
		}
	}
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.Close(pair[0])
		syscall.Close(pair[1])
	}
	if err != syscall.EPERM {
		panic("unexpected fixture socketpair policy")
	}

	want := syscall.EPERM
	if server {
		want = syscall.ENOSYS
	}
	if _, _, errno := syscall.Syscall(clone3, 0, 0, 0); errno != want {
		panic("unexpected clone3 policy")
	}
	// Use invalid arguments so the probes cannot change job state.
	for _, nr := range []uintptr{
		uringSetup, uringEnter, uringRegister, pidfdGetfd,
		syscall.SYS_IOCTL, syscall.SYS_MKNODAT, syscall.SYS_UNSHARE, syscall.SYS_SETNS,
	} {
		if _, _, errno := syscall.Syscall6(nr, ^uintptr(0), 0, 0, 0, 0, 0); errno != syscall.EPERM {
			panic("unexpected fixture syscall policy")
		}
	}
}
