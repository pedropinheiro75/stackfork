// Package session guards the service routes of one disposable VM.
package session

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

var (
	ErrBusy    = errors.New("guest session still active or suspended")
	ErrRetired = errors.New("guest session retired")
)

// Host owns a single transport. Its zero value accepts a boot.
type Host struct {
	mu      sync.Mutex
	current *boot
	paused  *Pause
}

// Boot identifies one connection even if a restored journal repeats a
// generation. Keep this handle with the callback that owns the request.
type Boot struct{ *boot }

type boot struct {
	host     *Host
	routes   []relay.Route
	wire     io.Closer
	life     context.Context
	cancel   context.CancelFunc
	active   sync.WaitGroup
	inFlight [2]int
	opened   bool
	drained  chan struct{}
	failure  error
}

// Begin takes ownership of wire on success. Close must interrupt I/O.
// Supply a new transport and fresh credentials for every boot.
func (h *Host) Begin(wire io.Closer, routes ...relay.Route) (*Boot, error) {
	if wire == nil || len(routes) < 1 || len(routes) > 2 {
		return nil, relay.ErrProtocol
	}
	for i, r := range routes {
		if r.Project == ([32]byte{}) || r.Service == 0 || r.Generation == 0 || i > 0 && routes[0].Project == r.Project {
			return nil, relay.ErrProtocol
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.current != nil || h.paused != nil {
		return nil, ErrBusy
	}
	life, cancel := context.WithCancel(context.Background())
	s := &boot{host: h, wire: wire, routes: append([]relay.Route(nil), routes...), life: life, cancel: cancel, drained: make(chan struct{})}
	h.current = s
	return &Boot{s}, nil
}

// Allows checks the boot and route at admission. Check the project's
// journal separately. Revocation cannot recall a file already released.
func (s *Boot) Allows(r relay.Route) bool {
	if s == nil || s.boot == nil {
		return false
	}
	h := s.host
	h.mu.Lock()
	defer h.mu.Unlock()
	return s.routeIndex(r) >= 0
}

// The relay and boot retirement can both close this transport. Share
// the first result, including a failure that must block the next boot.
type relayWire struct {
	relay.Wire
	closeOnce func() error
}

func (w relayWire) Close() error { return w.closeOnce() }

// OpenRelay starts the host relay on the original single-service wire.
// Call it inside Run after any startup file delivery. A failed open
// consumes the transport. Retire this boot before attempting another.
func (s *Boot) OpenRelay(r relay.Route, key relay.Key, series bool) (*relay.Link, error) {
	h := s.host
	h.mu.Lock()
	wire, ok := s.wire.(relay.Wire)
	if s.routeIndex(r) < 0 {
		h.mu.Unlock()
		return nil, ErrRetired
	}
	if !ok || len(s.routes) != 1 || s.opened {
		h.mu.Unlock()
		return nil, relay.ErrProtocol
	}
	s.opened = true
	wire = relayWire{wire, sync.OnceValue(wire.Close)}
	s.wire = wire
	h.mu.Unlock()
	if series {
		return relay.OpenSeries(wire, relay.Host, r, key)
	}
	return relay.Open(wire, relay.Host, r, key)
}

// Caller holds the host lock.
func (s *Boot) routeIndex(r relay.Route) int {
	if s.host.current == s.boot && s.life.Err() == nil {
		for i, route := range s.routes {
			if route == r {
				return i
			}
		}
	}
	return -1
}

// Advance replaces a drained route after the supervisor has retired the old
// job. Only the next generation of the same service is eligible. Admission
// to the replacement still requires a new journal reservation.
func (s *Boot) Advance(old, next relay.Route) error {
	h := s.host
	h.mu.Lock()
	defer h.mu.Unlock()
	index := s.routeIndex(old)
	if index < 0 {
		return ErrRetired
	}
	if next.Project != old.Project || next.Service != old.Service || next.Generation == 0 || next.Generation != old.Generation+1 {
		return relay.ErrProtocol
	}
	if s.inFlight[index] != 0 {
		return ErrBusy
	}
	s.routes[index] = next
	return nil
}

// Run owns an operation until fn returns. The callback must honor ctx.
// Discard its result if retirement won. Never retry an uncertain write.
func (s *Boot) Run(ctx context.Context, r relay.Route, fn func(context.Context) error) error {
	if fn == nil {
		return relay.ErrProtocol
	}
	h := s.host
	h.mu.Lock()
	index := s.routeIndex(r)
	if index < 0 {
		h.mu.Unlock()
		return ErrRetired
	}
	s.inFlight[index]++
	s.active.Add(1)
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		s.inFlight[index]--
		h.mu.Unlock()
		s.active.Done()
	}()
	call, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.life, cancel)
	defer stop()
	if s.life.Err() != nil {
		return ErrRetired
	}
	if err := call.Err(); err != nil {
		return err
	}
	err := fn(call)
	if s.life.Err() != nil {
		return ErrRetired
	}
	if call.Err() != nil {
		return call.Err()
	}
	return err
}

// Called with the host lock held. No new Add is possible after cancel.
// Close outside the lock to unblock a callback waiting on the transport.
func (s *boot) revoke() {
	if s.life.Err() != nil {
		return
	}
	s.cancel()
	go func() {
		err := s.wire.Close()
		s.active.Wait()
		h := s.host
		h.mu.Lock()
		defer h.mu.Unlock()
		s.failure = err
		if err == nil {
			h.current = nil
		}
		close(s.drained)
	}()
}

// Retire starts teardown even when ctx is canceled. Retry the wait on
// the same boot. A failed close leaves the host unavailable.
func (s *Boot) Retire(ctx context.Context) error {
	s.host.mu.Lock()
	s.revoke()
	s.host.mu.Unlock()
	select {
	case <-s.drained:
		return s.failure
	default:
	}
	select {
	case <-s.drained:
		return s.failure
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Pause is the only handle that can resume this suspension.
type Pause struct {
	host     *Host
	previous *Boot
}

// Suspend blocks new boots and revokes the current connection. It writes
// no project state. A later suspend invalidates earlier resume signals.
func (h *Host) Suspend() *Pause {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := &Pause{host: h}
	h.paused = p
	if h.current != nil {
		p.previous = &Boot{h.current}
		h.current.revoke()
	}
	return p
}

// Resume permits a new boot after the old connection drains. It never
// reopens the previous connection or publishes its routes again.
func (p *Pause) Resume(ctx context.Context) error {
	h := p.host
	if p.previous != nil {
		if err := p.previous.Retire(ctx); err != nil {
			return err
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.paused != p {
		return ErrRetired
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	h.paused = nil
	return nil
}
