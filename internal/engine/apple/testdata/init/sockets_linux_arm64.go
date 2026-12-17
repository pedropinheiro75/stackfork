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
	pidfdGetfd    = 438
)

// Only the trusted guest supervisor needs a socket. Install this test
// policy after exec, before a built-in fixture opens any data files.
// Threads already exist by the time the Go runtime reaches main.
func restrictSockets() {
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
	for _, nr := range []uint32{syscall.SYS_SOCKET, syscall.SYS_SOCKETPAIR, uringSetup, uringEnter, uringRegister, pidfdGetfd} {
		rules = append(rules,
			syscall.SockFilter{Code: equal, K: nr, Jf: 1},
			syscall.SockFilter{Code: ret, K: deny})
	}
	rules = append(rules, syscall.SockFilter{Code: ret, K: allow})
	program := syscall.SockFprog{Len: uint16(len(rules)), Filter: &rules[0]}
	result, _, errno := syscall.Syscall(syscall.SYS_SECCOMP, setModeFilter, syncThreads, uintptr(unsafe.Pointer(&program)))
	runtime.KeepAlive(rules)
	if errno != 0 || result != 0 {
		// A positive result identifies a thread that could not sync.
		panic("failed to restrict fixture sockets")
	}
}

func assertSocketsDenied() {
	for _, family := range []int{syscall.AF_UNIX, afVsock} {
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

	// Invalid arguments ensure a missing rule cannot create a ring or
	// duplicate a descriptor. A matching rule must reject the call first.
	for _, nr := range []uintptr{uringSetup, uringEnter, uringRegister, pidfdGetfd} {
		if _, _, errno := syscall.Syscall6(nr, ^uintptr(0), 0, 0, 0, 0, 0); errno != syscall.EPERM {
			panic("unexpected descriptor policy")
		}
	}
}
