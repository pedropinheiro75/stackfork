//go:build enginevm

package apple

import (
	"context"
	"errors"
	"net"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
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

func TestPowerTimestamp(t *testing.T) {
	for _, n := range []int{0, 12, 14, 15, 16, 17} {
		raw := make([]byte, n)
		if n > 12 {
			raw[12] = 1
		}
		value, err := timestamp(string(raw))
		if n == 15 || n == 16 {
			if err != nil || value != string(make([]byte, 12)) {
				t.Fatal("invalid timestamp comparison", n, err)
			}
		} else if err == nil {
			t.Fatal("accepted invalid timestamp", n)
		}
	}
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

func (g *readiness) openSession(conn net.Conn, sample func() (powerState, error)) (*powerConn, error) {
	initial, err := sample()
	if err != nil {
		return nil, err
	}
	c := &powerConn{Conn: conn, host: g.host, initial: initial, sample: sample}
	if g.launch != nil {
		c.interrupt = g.launch.gate.Interrupt
	}
	routes := []relay.Route{relayRoute(g.route)}
	if g.pair != nil {
		routes = append(routes, relayRoute(g.pair.first))
	}
	c.boot, err = g.host.Begin(c, routes...)
	if err != nil {
		return nil, err
	}
	g.connection.Store(c)
	return c, nil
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

func (c *powerConn) retire(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.boot.Retire(ctx); err != nil {
		t.Error(err)
	}
}

// Change only the sampled timestamp. The Mac stays awake.
func TestHostSuspend(t *testing.T) { runScenario(t, probe.InterruptResponse, suspendHost) }

func (g *readiness) powerSample() (powerState, error) {
	state, err := macPower()
	if g.changed.Load() {
		state.wake += " changed"
	}
	return state, err
}

func (g *readiness) resume(t *testing.T, ctx context.Context) {
	c := g.connection.Load()
	if err := c.boot.Retire(ctx); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	p := c.pause
	c.mu.Unlock()
	if p == nil || c.boot.Allows(relayRoute(g.route)) {
		t.Fatal("suspend did not retire the boot")
	}
	if err := p.Resume(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestPowerBoundary(t *testing.T) {
	for _, kind := range []string{"sleep", "wake", "unavailable"} {
		t.Run(kind, func(t *testing.T) {
			g := &readiness{host: &session.Host{}}
			g.route.Project[0] = 1
			g.route.Slot = 1
			g.route.Generation = 2
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			var state powerState
			var failure error
			c, err := g.openSession(a, func() (powerState, error) { return state, failure })
			if err != nil {
				t.Fatal(err)
			}
			defer c.retire(t)
			switch kind {
			case "sleep":
				state.sleep = "next"
			case "wake":
				state.wake = "next"
			case "unavailable":
				failure = errors.New("unavailable")
			}
			if err := b.SetDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			sent := make(chan error, 1)
			go func() { _, err := b.Write([]byte{1}); sent <- err }()
			var buf [1]byte
			if n, err := c.Read(buf[:]); n != 0 || buf[0] != 0 || err != session.ErrRetired {
				t.Fatal("late bytes", n, err)
			}
			if err := <-sent; err != nil {
				t.Fatal(err)
			}
			if _, err := c.Write(buf[:]); err != session.ErrRetired {
				t.Fatal(err)
			}
			g.resume(t, t.Context())
			// Even the same route and generation require a new boot handle.
			x, y := net.Pipe()
			defer y.Close()
			next, err := g.openSession(x, macPower)
			if err != nil {
				t.Fatal(err)
			}
			defer next.retire(t)
			if c.check() || c.boot.Allows(relayRoute(g.route)) || !next.boot.Allows(relayRoute(g.route)) {
				t.Fatal("invalid replacement")
			}
		})
	}
}
