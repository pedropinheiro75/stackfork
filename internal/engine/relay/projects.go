package relay

import (
	"context"
	"time"
)

// Projects assigns one slot to each of two projects on the same
// control connection. Neither endpoint can select a slot by number.
type Projects struct{ link *Link }

// OpenProjects takes ownership of wire on success. Both supervisors
// must authorize the same ordered routes and use a fresh key per boot.
func OpenProjects(wire Wire, role Role, first, second Route, key Key) (*Projects, error) {
	return openProjects(wire, role, first, second, key, nil)
}

// OpenProjectSeries keeps the first project single-use and gives the second
// up to SeriesLimit serial calls. Both endpoints must select this profile.
func OpenProjectSeries(wire Wire, role Role, first, second Route, key Key) (*Projects, error) {
	return openProjects(wire, role, first, second, key, newSeries(role))
}

// ProjectReads is the number of serial calls of each project in
// OpenProjectReads. Both ends of that profile depend on it.
const ProjectReads = 4

// OpenProjectReads gives each project its own ProjectReads serial calls. Both
// keep the generation of their route until the link closes, and neither has a
// successor. The profile has a binding of its own, so both endpoints must select
// it.
func OpenProjectReads(wire Wire, role Role, first, second Route, key Key) (*Projects, error) {
	s := newSeries(role)
	s.first = newSeries(role)
	s.fixed = true
	s.limit, s.first.limit = ProjectReads, ProjectReads
	return openProjects(wire, role, first, second, key, s)
}

// OpenProjectCycle gives the first project a serial slot. The second
// gets two turns (read and sleep) and its successor gets three (wake,
// read and stop). Both ends must agree before opening the connection.
func OpenProjectCycle(wire Wire, role Role, first, second Route, key Key) (*Projects, error) {
	return openCycle(wire, role, first, second, key, false)
}

// OpenProjectRetry gives the first successor one turn to report an
// interrupted launch. The next three turns belong to a fresh generation.
// A transport error still ends the series.
func OpenProjectRetry(wire Wire, role Role, first, second Route, key Key) (*Projects, error) {
	return openCycle(wire, role, first, second, key, true)
}

func openCycle(wire Wire, role Role, first, second Route, key Key, retry bool) (*Projects, error) {
	if second.Generation == ^uint64(0) || (retry && second.Generation == ^uint64(0)-1) {
		return nil, ErrProtocol
	}
	s := newSeries(role)
	s.first = newSeries(role)
	s.primary = second
	s.limit = 5
	if retry {
		s.retry = true
		s.limit++
	}
	return openProjects(wire, role, first, second, key, s)
}

func openProjects(wire Wire, role Role, first, second Route, key Key, s *series) (*Projects, error) {
	if !second.valid() || first.Project == second.Project {
		return nil, ErrProtocol
	}
	l, err := openLink(wire, role, first, second, key, s)
	if err != nil {
		return nil, err
	}
	return &Projects{link: l}, nil
}

// Done closes when the relay starts shutting down, including on wire loss.
func (p *Projects) Done() <-chan struct{} { return p.link.Done() }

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
	if s := p.link.series; s != nil && s.first != nil && !s.fixed {
		next := p.link.peer
		next.Generation++
		if r == next {
			return 2
		}
		if s.retry {
			next.Generation++
			if r == next {
				return 2
			}
		}
	}
	return 0 // claim rejects this before consuming either slot.
}

func (p *Projects) Call(ctx context.Context, r Route, data []byte) ([]byte, error) {
	return p.link.callRoute(ctx, p.slot(r), r, data)
}

func (p *Projects) Respond(ctx context.Context, r Route, handle func(context.Context, []byte) ([]byte, error)) error {
	return p.link.respondRoute(ctx, p.slot(r), r, handle)
}

// Exchange consumes this project's only slot for a bounded stream.
func (p *Projects) Exchange(ctx context.Context, r Route, data []byte, run func(context.Context, *Stream) error) error {
	return p.link.Exchange(ctx, p.slot(r), data, run)
}

// ServeExchange accepts a stream only on the assigned project route.
func (p *Projects) ServeExchange(ctx context.Context, r Route, run func(context.Context, []byte, *Stream) error) error {
	return p.link.ServeExchange(ctx, p.slot(r), run)
}

// RetireSeries ends the second project's series between successful calls.
// Cancel an active call through its context. Even a failed notification
// consumes the series locally, so an uncertain write is never retried.
func (p *Projects) RetireSeries(ctx context.Context, r Route) error {
	l := p.link
	s := l.series
	if l.role != Host || s == nil || s.first != nil || p.slot(r) != 2 || !s.busy.CompareAndSwap(false, true) {
		return ErrProtocol
	}
	defer s.busy.Store(false)
	if s.completed == 0 || s.completed >= SeriesLimit {
		return ErrProtocol
	}
	s.completed = SeriesLimit
	return l.send(ctx, cancelFlag|2, []byte{0})
}
