package guest

import (
	"errors"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// Linux bpf(2) command numbers and the cgroup device hook.
const (
	progLoad      = 5
	progAttach    = 8
	progQuery     = 16
	cgroupDevice  = 6
	deviceProgram = 15
)

// denyDevices installs a two-instruction program in a new job cgroup.
// A zero return denies device opens and creation. Inherited descriptors
// remain usable, so the bootstrap must still check them before exec.
func denyDevices(group *os.File) error {
	type instruction struct {
		opcode, registers uint8
		offset            int16
		immediate         int32
	}
	code := [...]instruction{
		{opcode: 0xb7}, // r0 = 0
		{opcode: 0x95}, // exit
	}
	license := [4]byte{'M', 'I', 'T'}
	load := struct {
		kind, count    uint32
		instructions   *instruction
		license        *byte
		level, size    uint32
		log            uint64
		version, flags uint32
	}{kind: deviceProgram, count: uint32(len(code)), instructions: &code[0], license: &license[0]}
	// A signal can interrupt the kernel verifier. Retry only that
	// transient load failure, before any program has been attached.
	var fd uintptr
	var errno syscall.Errno
	for range 5 {
		fd, _, errno = syscall.Syscall(syscall.SYS_BPF, progLoad, uintptr(unsafe.Pointer(&load)), unsafe.Sizeof(load))
		if errno != syscall.EAGAIN {
			break
		}
	}
	runtime.KeepAlive(&load)
	if errno != 0 {
		return os.NewSyscallError("load device policy", errno)
	}
	// The cgroup keeps the reference until it is removed.
	attach := struct{ group, program, kind, flags uint32 }{uint32(group.Fd()), uint32(fd), cgroupDevice, 0}
	_, _, errno = syscall.Syscall(syscall.SYS_BPF, progAttach, uintptr(unsafe.Pointer(&attach)), unsafe.Sizeof(attach))
	runtime.KeepAlive(group)
	closeErr := syscall.Close(int(fd))
	if errno != 0 {
		return os.NewSyscallError("attach device policy", errno)
	}
	return closeErr
}

// CheckDevicePolicy verifies that the job's private cgroup still has
// one device program after the supervisor closed its program descriptor.
func (c *Child) CheckDevicePolicy() error {
	group, err := os.Open(c.dir)
	if err != nil {
		return err
	}
	defer group.Close()
	var id uint32
	query := struct {
		group, kind, flags, attachFlags uint32
		ids                             *uint32
		count, pad                      uint32
	}{group: uint32(group.Fd()), kind: cgroupDevice, ids: &id, count: 1}
	_, _, errno := syscall.Syscall(syscall.SYS_BPF, progQuery, uintptr(unsafe.Pointer(&query)), unsafe.Sizeof(query))
	runtime.KeepAlive(group)
	if errno != 0 {
		return os.NewSyscallError("query device policy", errno)
	}
	if query.count != 1 || id == 0 {
		return errors.New("missing guest device policy")
	}
	return nil
}
