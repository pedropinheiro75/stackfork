package main

import (
	"syscall"
	"unsafe"
)

// The pinned kernel supports capabilities 0 through CAP_CHECKPOINT_RESTORE.
// Reject a different range until the job policy has been reviewed.
const lastCapability = 40

func dropCapabilities() {
	// Bounding sets are per thread. Keep CAP_SETPCAP effective until all
	// threads have dropped every bit, including CAP_SETPCAP itself.
	for cap := uintptr(0); cap <= lastCapability; cap++ {
		if _, _, e := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, syscall.PR_CAPBSET_DROP, cap, 0, 0, 0, 0); e != 0 {
			panic(e)
		}
	}

	// Linux capability ABI v3, PID zero for the calling thread. Clearing
	// the permitted and inheritable sets also clears the ambient set.
	header := struct{ version, pid uint32 }{version: 0x20080522}
	var empty [2]struct{ effective, permitted, inheritable uint32 }
	if _, _, e := syscall.AllThreadsSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&header)), uintptr(unsafe.Pointer(&empty)), 0); e != 0 {
		panic(e)
	}
	assertEmptyBounds()
}

func assertEmptyBounds() {
	for cap := uintptr(0); cap <= lastCapability; cap++ {
		value, _, e := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, syscall.PR_CAPBSET_READ, cap, 0, 0, 0, 0)
		if e != 0 || value != 0 {
			panic("nonempty capability bounding set")
		}
	}
	if _, _, e := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, syscall.PR_CAPBSET_READ, lastCapability+1, 0, 0, 0, 0); e != syscall.EINVAL {
		panic("unexpected capability range")
	}
}
