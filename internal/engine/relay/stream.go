package relay

import (
	"context"
	"io"
	"sync/atomic"
)

// Each slot carries one request body followed by one response body.
// The sender must wait for consumption before it can send another chunk.
const (
	openFrame byte = 0x10
	dataFrame byte = 0x20
	ackFrame  byte = 0x30
	endFrame  byte = 0x40
	MaxChunks      = 128
)

const (
	blocked uint32 = iota
	wantBody
	wantAck
)

type flow struct {
	active atomic.Bool
	expect atomic.Uint32
	next   chan []byte
}

// Only the wire reader delivers frames. The only possible outstanding
// frame is the one for which the consumer has granted credit.
func (f *flow) deliver(kind byte, p []byte) bool {
	want := uint32(wantBody)
	switch kind {
	case dataFrame:
	case ackFrame, endFrame:
		if len(p) != 1 || p[0] != 0 {
			return false
		}
		if kind == ackFrame {
			want = wantAck
		}
		p = nil
	default:
		return false
	}
	if !f.expect.CompareAndSwap(want, blocked) {
		return false
	}
	select {
	case f.next <- p:
		return true
	default:
		return false
	}
}

// Stream belongs to one callback. Use its methods serially and return
// on the first error. The host sends first. The guest receives first.
type Stream struct {
	link        *Link
	id          byte
	ctx         context.Context
	flow        *flow
	sending     bool
	sent        int
	wrote, read bool
}

func (s *Stream) next() ([]byte, error) {
	var p []byte
	select {
	case <-s.link.life.Done():
	case <-s.ctx.Done():
	case p = <-s.flow.next:
	}
	// Link closure can also cancel the guest callback. Report the
	// transport failure even when both signals are ready.
	if s.link.life.Err() != nil {
		if s.link.invalid.Load() {
			return nil, ErrProtocol
		}
		return nil, io.ErrClosedPipe
	}
	return p, s.ctx.Err()
}

// Send waits until the peer accepts this chunk. Use 1 to Limit bytes.
func (s *Stream) Send(p []byte) error {
	if !s.sending || s.wrote || s.sent >= MaxChunks || len(p) == 0 || len(p) > Limit {
		return ErrProtocol
	}
	s.sent++

	if err := s.link.send(s.ctx, dataFrame|s.id, p); err != nil {
		return err
	}
	_, err := s.next()
	return err
}

// Finish ends this direction, including an empty body.
func (s *Stream) Finish() error {
	if !s.sending || s.wrote {
		return ErrProtocol
	}

	if err := s.link.send(s.ctx, endFrame|s.id, []byte{0}); err != nil {
		return err
	}
	s.wrote = true
	s.sending = false
	return nil
}

// Receive consumes one body. Return an error to withhold credit and stop.
func (s *Stream) Receive(consume func([]byte) error) error {
	if s.sending || s.read || consume == nil {
		return ErrProtocol
	}
	for n := 0; ; n++ {
		p, err := s.next()
		if err != nil {
			return err
		}
		if p == nil {
			s.read = true
			s.sending = true
			return nil
		}
		if n >= MaxChunks {
			return ErrProtocol
		}
		if err := consume(p); err != nil {
			return err
		}

		if err := s.link.send(s.ctx, ackFrame|s.id, []byte{0}); err != nil {
			return err
		}
	}
}

func (l *Link) transfer(ctx context.Context, id byte, run func(context.Context, *Stream) error) error {
	c := &l.calls[id-1]
	s := &Stream{link: l, id: id, ctx: ctx, flow: &c.flow, sending: l.role == Host}
	if err := run(ctx, s); err != nil {
		return err
	}
	if !s.read || !s.wrote {
		return ErrProtocol
	}
	return ctx.Err()
}

// Exchange sends a probe, a bounded upload and then reads the reply.
// The callback must honor ctx, finish the upload and consume the reply.
func (l *Link) Exchange(ctx context.Context, id byte, probe []byte, run func(context.Context, *Stream) error) error {
	if run == nil || l.claim(id, Host) != nil {
		return ErrProtocol
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	l.calls[id-1].flow.active.Store(true)
	if err := l.send(ctx, openFrame|id, probe); err != nil {
		return err
	}
	err := l.transfer(ctx, id, run)
	if err != nil {
		l.notifyCancel(id)
	}
	return err
}

// ServeExchange waits for one streaming request. The callback must
// honor ctx, consume the upload and finish the reply.
func (l *Link) ServeExchange(ctx context.Context, id byte, run func(context.Context, []byte, *Stream) error) error {
	if run == nil {
		return ErrProtocol
	}
	return l.handle(ctx, id, true, func(ctx context.Context, p []byte) error {
		return l.transfer(ctx, id, func(ctx context.Context, s *Stream) error { return run(ctx, p, s) })
	})
}
