//go:build darwin || linux

package wake

import (
	"context"
	"errors"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
)

var (
	ErrNotReady    = errors.New("unexpected guest service status")
	ErrStartupLost = errors.New("guest startup lost before readiness")
)

// Connect authenticates the dedicated API guest and publishes its
// reservation once. Supply fresh keys from the launch after file delivery.
// Use the client for observations. Finish owns shutdown and closes the link.
func (p *Process) Connect(key control.Key, service relay.Key, series bool) (*control.Client, error) {
	if !p.connecting.CompareAndSwap(false, true) {
		return nil, recovery.ErrStale
	}
	g := p.gate
	ctx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	stop := context.AfterFunc(g.life, cancel)
	defer stop()
	var client *control.Client
	err := p.boot.Run(ctx, p.route, func(call context.Context) error {
		if err := g.launchFailure(); err != nil {
			return err
		}
		link, err := p.boot.OpenRelay(p.route, service, series)
		if err != nil {
			return err
		}
		p.link = link
		client, err = control.Connect(call, link, key)
		if err != nil {
			return err
		}
		// The pinned init completes the API challenge before serving
		// control. It verifies the executable on every status request.
		status, err := client.Status(call)
		if err != nil {
			return err
		}
		if status.Running != 2 || status.MemoryBytes == 0 || status.MemoryBytes > 512<<20 {
			return ErrNotReady
		}
		return nil
	})
	if err == nil {
		err = p.live()
	}
	if err == nil {
		p.client = client
		err = g.publish(p.starting, p)
	}
	if err != nil {
		switch {
		case p.ctx.Err() != nil || !p.boot.Allows(p.route):
			g.Interrupt()
		case errors.Is(err, ErrNotReady):
			// Only an authenticated status can establish a service refusal.
			err = errors.Join(err, g.Stop())
		default:
			// EOF can precede the process exit notification. Preserve the
			// reservation in either order, even for a failed handshake.
			g.interruptIfActive(ErrStartupLost)
		}
		if p.link != nil {
			p.link.Close()
		}
		return nil, err
	}
	return client, nil
}

func (p *Process) live() error {
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if !p.boot.Allows(p.route) {
		return session.ErrRetired
	}
	select {
	case <-p.link.Done():
		return relay.ErrProtocol
	default:
		return nil
	}
}

// DispatchService waits for the single-service launcher to authenticate.
// Use the supplied link only during run. The handler owns the full exchange,
// including any reply to the original client.
func (g *Gate) DispatchService(ctx context.Context, run func(context.Context, recovery.Record, *relay.Link) error) error {
	if run == nil {
		return recovery.ErrInvalid
	}
	return g.Dispatch(ctx, func(ctx context.Context, ready recovery.Record) error {
		// The ready signal publishes the immutable process and link together.
		if g.demand == nil || g.demand.process == nil {
			return recovery.ErrInvalid
		}
		p := g.demand.process
		return p.boot.Run(ctx, p.route, func(call context.Context) error {
			if err := p.live(); err != nil {
				return err
			}
			return run(call, ready, p.link)
		})
	})
}
