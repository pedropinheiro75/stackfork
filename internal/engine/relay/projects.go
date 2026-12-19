package relay

import (
	"context"
	"time"
)

// Projects assigns one request to each of two projects on the same
// control connection. Neither endpoint can select a slot by number.
type Projects struct{ link *Link }

// OpenProjects takes ownership of wire on success. Both supervisors
// must authorize the same ordered routes and use a fresh key per boot.
func OpenProjects(wire Wire, role Role, first, second Route, key Key) (*Projects, error) {
	if !second.valid() || first.Project == second.Project {
		return nil, ErrProtocol
	}
	l, err := open(wire, role, first, second, key)
	if err != nil {
		return nil, err
	}
	return &Projects{link: l}, nil
}

func (p *Projects) Close() error                  { return p.link.Close() }
func (p *Projects) SetDeadline(t time.Time) error { return p.link.SetDeadline(t) }
func (p *Projects) Read(b []byte) (int, error)    { return p.link.Read(b) }
func (p *Projects) Write(b []byte) (int, error)   { return p.link.Write(b) }

func (p *Projects) slot(r Route) byte {
	switch r {
	case p.link.route:
		return 1
	case p.link.peer:
		return 2
	}
	return 0 // claim rejects this before consuming either slot.
}

func (p *Projects) Call(ctx context.Context, r Route, data []byte) ([]byte, error) {
	return p.link.Call(ctx, p.slot(r), data)
}

func (p *Projects) Respond(ctx context.Context, r Route, handle func(context.Context, []byte) ([]byte, error)) error {
	return p.link.Respond(ctx, p.slot(r), handle)
}

// Exchange consumes this project's only slot for a bounded stream.
func (p *Projects) Exchange(ctx context.Context, r Route, data []byte, run func(context.Context, *Stream) error) error {
	return p.link.Exchange(ctx, p.slot(r), data, run)
}

// ServeExchange accepts a stream only on the assigned project route.
func (p *Projects) ServeExchange(ctx context.Context, r Route, run func(context.Context, []byte, *Stream) error) error {
	return p.link.ServeExchange(ctx, p.slot(r), run)
}
