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

// Inherited descriptors remain usable under either policy. The bootstrap
// checks them before exec. No job may create a device.
func restrictDevices(group *os.File, nullOnly bool) error {
	type instruction struct {
		opcode, registers uint8
		offset            int16
		immediate         int32
	}
	code := []instruction{
		{opcode: 0xb7}, // r0 = 0
		{opcode: 0x95}, // exit
	}
	if nullOnly {
		// linux/bpf.h struct bpf_cgroup_dev_ctx holds access_type,
		// major and minor as three u32 fields. Match exact access types
		// so mknod and unknown bits always take the denial path.
		const (
			char  = 2
			read  = 2 << 16
			write = 4 << 16
		)
		code = []instruction{
			{opcode: 0xb7}, // r0 = deny
			{opcode: 0x61, registers: 0x12, offset: 4},            // r2 = major
			{opcode: 0x55, registers: 2, immediate: 1, offset: 7}, // jne exit
			{opcode: 0x61, registers: 0x12, offset: 8},            // r2 = minor
			{opcode: 0x55, registers: 2, immediate: 3, offset: 5}, // jne exit
			{opcode: 0x61, registers: 0x12},                       // r2 = access_type
			{opcode: 0x15, registers: 2, immediate: char | read, offset: 2},
			{opcode: 0x15, registers: 2, immediate: char | write, offset: 1},
			{opcode: 0x55, registers: 2, immediate: char | read | write, offset: 1},
			{opcode: 0xb7, immediate: 1}, // r0 = allow
			{opcode: 0x95},
		}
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
