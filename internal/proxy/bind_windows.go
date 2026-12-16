package proxy

import "syscall"

func exclusiveBind(_, _ string, c syscall.RawConn) error {
	// Winsock defines SO_EXCLUSIVEADDRUSE as the complement of SO_REUSEADDR.
	var setErr error
	if err := c.Control(func(fd uintptr) {
		setErr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, ^syscall.SO_REUSEADDR, 1)
	}); err != nil {
		return err
	}
	return setErr
}
