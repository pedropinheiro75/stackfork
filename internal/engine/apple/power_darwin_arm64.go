//go:build enginevm

package apple

import (
	"errors"
	"net"
	"sync"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/session"
)

type powerState struct{ sleep, wake string }

// Darwin arm64 timeval has eight seconds bytes, four microseconds
// bytes and four padding bytes. Sysctl may strip one trailing NUL.
func timestamp(raw string) (string, error) {
	if len(raw) != 15 && len(raw) != 16 {
		return "", errors.New("invalid host power timestamp")
	}
	return raw[:12], nil
}

func macPower() (powerState, error) {
	sleep, err := syscall.Sysctl("kern.sleeptime")
	if err != nil {
		return powerState{}, err
	}
	wake, err := syscall.Sysctl("kern.waketime")
	if err != nil {
		return powerState{}, err
	}
	sleep, err = timestamp(sleep)
	if err != nil {
		return powerState{}, err
	}
	wake, err = timestamp(wake)
	return powerState{sleep, wake}, err
}

// The launcher and relay share a transport. Both can request close.
// Serialize the last power check with close so an obsolete connection
// cannot revoke a replacement that uses the same host.
type powerConn struct {
	net.Conn
	host      *session.Host
	boot      *session.Boot
	initial   powerState
	sample    func() (powerState, error)
	interrupt func()
	mu        sync.Mutex
	closed    bool
	failure   error
	pause     *session.Pause
}

func (c *powerConn) check() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.pause != nil {
		return false
	}
	state, err := c.sample()
	if err == nil && state == c.initial {
		return true
	}
	c.pause = c.host.Suspend()
	if c.interrupt != nil {
		c.interrupt()
	}
	return false
}

func (c *powerConn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		c.closed = true
		c.failure = c.Conn.Close()
	}
	return c.failure
}

func (c *powerConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 && !c.check() {
		clear(p[:n])
		return 0, session.ErrRetired
	}
	return n, err
}

func (c *powerConn) Write(p []byte) (int, error) {
	if !c.check() {
		return 0, session.ErrRetired
	}
	return c.Conn.Write(p)
}
