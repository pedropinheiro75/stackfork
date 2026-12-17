//go:build !unix && !windows

package proxy

import (
	"errors"
	"syscall"
)

func exclusiveBind(_, _ string, _ syscall.RawConn) error {
	return errors.New("exclusive host proxy binding is unavailable")
}
