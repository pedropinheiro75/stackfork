//go:build unix

package proxy

import "syscall"

// A more-specific bind must not shadow a wildcard listener on macOS.
func exclusiveBind(_, _ string, c syscall.RawConn) error {
	var setErr error
	if err := c.Control(func(fd uintptr) {
		setErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 0)
	}); err != nil {
		return err
	}
	return setErr
}
