// Package forward reserves loopback service ports across guest restarts.
package forward

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/proxy"
)

type Service struct {
	Project [32]byte
	Slot    uint16
}

type Route struct {
	Service
	Generation uint64
}

// Handler owns one accepted stream until it returns. It must honor
// cancellation during setup and close any upstream handles before return.
// Only the supervisor supplies the route. Never replay a failed write.
type Handler func(context.Context, Route, net.Conn)

var (
	ErrRoute = errors.New("invalid or stale service route")
	ErrBusy  = errors.New("service port still in use")
)

const maxStreams = 64

type generation struct {
	route   Route
	serve   Handler
	ctx     context.Context
	cancel  context.CancelFunc
	active  int
	drained chan struct{}
}

// Port owns one service for its entire lifetime. Use a new port for a
// different service. The generation high-water mark survives retirement.
type Port struct {
	service  Service
	listener net.Listener
	stopped  chan struct{}

	mu      sync.Mutex
	current *generation
	closed  bool
	failure error
}

// Reserve binds 127.0.0.1 only. Pass zero for a kernel-assigned port.
func Reserve(service Service, port int) (*Port, error) {
	if service.Project == [32]byte{} || service.Slot == 0 {
		return nil, ErrRoute
	}
	ln, err := proxy.ListenLoopback(port)
	if err != nil {
		return nil, err
	}
	p := &Port{service: service, listener: ln, stopped: make(chan struct{})}
	go p.accept()
	return p, nil
}

// Service returns the immutable owner of this reservation.
func (p *Port) Service() Service { return p.service }

func (p *Port) Address() string { return p.listener.Addr().String() }

// Activate admits connections to a strictly newer launch. The caller
// must verify the launch against its persistent record before activation.
func (p *Port) Activate(route Route, serve Handler) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return net.ErrClosed
	}
	if route.Service != p.service || route.Generation == 0 || serve == nil {
		return ErrRoute
	}
	if g := p.current; g != nil {
		if route.Generation <= g.route.Generation {
			return ErrRoute
		}
		if g.ctx.Err() == nil || g.active != 0 {
			return ErrBusy
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.current = &generation{route: route, serve: serve, ctx: ctx, cancel: cancel, drained: make(chan struct{})}
	return nil
}

// Wait reports an unexpected listener failure to the supervisor. On
// failure remove the proxy route and call Close to finish draining.
func (p *Port) Wait() error {
	<-p.stopped
	return p.failure
}

func (p *Port) accept() {
	defer close(p.stopped)
	const initial = 5 * time.Millisecond
	delay := initial
	for {
		conn, err := p.listener.Accept()
		p.mu.Lock()
		if err != nil {
			if p.closed {
				p.mu.Unlock()
				return
			}
			// Limit both the retry rate and total time spent queuing
			// new connections while resources are unavailable.
			var ne net.Error
			if errors.As(err, &ne) && ne.Temporary() && delay <= 160*time.Millisecond {
				p.mu.Unlock()
				time.Sleep(delay)
				delay *= 2
				continue
			}
			p.closed = true
			p.failure = err
			p.retire()
			p.mu.Unlock()
			p.listener.Close()
			return
		}
		delay = initial
		g := p.current
		if p.closed || g == nil || g.ctx.Err() != nil || g.active >= maxStreams {
			p.mu.Unlock()
			conn.Close()
			continue
		}
		g.active++
		p.mu.Unlock()
		go p.handle(g, conn)
	}
}

func (p *Port) handle(g *generation, conn net.Conn) {
	stop := context.AfterFunc(g.ctx, func() { conn.Close() })
	if g.ctx.Err() == nil {
		g.serve(g.ctx, g.route, conn)
	}
	stop()
	conn.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	g.active--
	if g.active == 0 && g.ctx.Err() != nil {
		g.serve = nil
		close(g.drained)
	}
}

// Caller holds p.mu.
func (p *Port) retire() {
	if g := p.current; g != nil && g.ctx.Err() == nil {
		g.cancel()
		if g.active == 0 {
			g.serve = nil
			close(g.drained)
		}
	}
}

// Retire stops admission and interrupts existing streams. A timeout
// leaves the port reserved and the generation draining. A delayed stop
// for an older generation cannot disconnect the current one.
func (p *Port) Retire(ctx context.Context, route Route) error {
	p.mu.Lock()
	g := p.current
	if g == nil || route != g.route {
		p.mu.Unlock()
		return ErrRoute
	}
	p.retire()
	p.mu.Unlock()
	return wait(ctx, g.drained)
}

func wait(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close permanently stops admission. Remove the proxy route first.
// On timeout, call Close again to finish releasing the reservation.
func (p *Port) Close(ctx context.Context) error {
	p.mu.Lock()
	p.closed = true
	p.retire()
	g, failure := p.current, p.failure
	p.mu.Unlock()
	if g != nil {
		if err := wait(ctx, g.drained); err != nil {
			return err
		}
	}
	if err := p.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	if err := wait(ctx, p.stopped); err != nil {
		return err
	}
	return failure
}
