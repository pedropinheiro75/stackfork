// Package relay carries lifecycle traffic and two bounded service calls
// over one private connection. It is limited to the trusted VM fixture.
package relay

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// Wire is a private, full-duplex transport. Close must unblock I/O.
type Wire interface {
	io.ReadWriteCloser
	SetReadDeadline(time.Time) error
	SetWriteDeadline(time.Time) error
}

type Route struct {
	Project    [32]byte
	Generation uint64
	Service    uint16
}

// Key belongs to exactly one disposable connection. It must never be
// shared with the lifecycle handshake or reused after a disconnect.
type Key [32]byte

func NewKey() Key {
	var key Key
	rand.Read(key[:])
	return key
}

type Role byte

const (
	Host       Role = 1
	Guest      Role = 2
	Limit           = 126
	timeout         = 3 * time.Second
	cancelFlag byte = 0x80
	// Both directions use the same key. Together they stay below 2^32.
	maxSequence = 1<<31 - 1
)

var ErrProtocol = errors.New("invalid guest relay exchange")

type call struct {
	flow   flow
	used   atomic.Bool
	sent   atomic.Bool
	in     chan []byte
	remote context.Context
	cancel context.CancelFunc
}

// Link implements the lifecycle stream. Calls use separate, bounded slots.
type Link struct {
	wire          Wire
	role          Role
	route, peer   Route
	aead          cipher.AEAD
	control, feed net.Conn
	pipeMu        sync.Mutex // Serialize deadline changes with pipe retirement.
	calls         [2]call
	series        *series
	life          context.Context
	cancel        context.CancelFunc
	invalid       atomic.Bool
	once          sync.Once
	writer        chan struct{}
	sequence      uint64
	deadline      atomic.Pointer[time.Time]
}

// Open takes ownership of wire on success. Use a new independent key for
// every connection. This fixture has no reconnect within a boot.
func Open(wire Wire, role Role, route Route, key Key) (*Link, error) {
	return open(wire, role, route, Route{}, key)
}

func (r Route) valid() bool {
	return r.Project != [32]byte{} && r.Generation != 0 && r.Service != 0
}

func open(wire Wire, role Role, route, peer Route, key Key) (*Link, error) {
	return openLink(wire, role, route, peer, key, nil)
}

func openLink(wire Wire, role Role, route, peer Route, key Key, series *series) (*Link, error) {
	if wire == nil || (role != Host && role != Guest) || !route.valid() || key == (Key{}) {
		return nil, ErrProtocol
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	if err := wire.SetReadDeadline(time.Time{}); err != nil {
		return nil, err
	}
	reader, feed := net.Pipe()
	life, cancel := context.WithCancel(context.Background())
	l := &Link{series: series, wire: wire, role: role, route: route, peer: peer, aead: aead, control: reader, feed: feed,
		life: life, cancel: cancel, writer: make(chan struct{}, 1)}
	for i := range l.calls {
		l.calls[i].flow.next = make(chan []byte, 1)
		l.calls[i].in = make(chan []byte, 1)
		l.calls[i].remote, l.calls[i].cancel = context.WithCancel(life)
	}
	go l.readLoop()
	return l, nil
}

// Done closes when the relay starts shutting down, including on wire loss.
func (l *Link) Done() <-chan struct{} { return l.life.Done() }

func (l *Link) Close() error {
	l.close(false)
	return nil
}

func (l *Link) close(invalid bool) {
	l.once.Do(func() {
		l.invalid.Store(invalid)
		l.cancel()
		l.wire.Close()
		// net.Pipe keeps its deadline timers after Close and rejects
		// later resets. Stop both before waking readers with EOF.
		l.pipeMu.Lock()
		l.control.SetReadDeadline(time.Time{})
		l.feed.SetWriteDeadline(time.Time{})
		l.feed.Close()
		l.pipeMu.Unlock()
	})
}

func (l *Link) SetDeadline(t time.Time) error {
	l.pipeMu.Lock()
	defer l.pipeMu.Unlock()
	l.deadline.Store(&t)
	return l.control.SetReadDeadline(t)
}

func (l *Link) Read(p []byte) (int, error) {
	n, err := l.control.Read(p)
	if err == io.EOF && l.invalid.Load() {
		return n, ErrProtocol
	}
	return n, err
}

func (l *Link) Write(p []byte) (int, error) {
	ctx := context.Background()
	if d := l.deadline.Load(); d != nil && !d.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, *d)
		defer cancel()
	}
	if err := l.send(ctx, 0, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (r Route) appendTo(b []byte) []byte {
	b = append(b, r.Project[:]...)
	b = binary.BigEndian.AppendUint64(b, r.Generation)
	return binary.BigEndian.AppendUint16(b, r.Service)
}

func (l *Link) binding(sender Role, seq uint64) []byte {
	b := l.route.appendTo(append([]byte("stackfork/relay/v1"), byte(sender)))
	if l.peer != (Route{}) {
		b = l.peer.appendTo(b)
	}
	if l.series != nil {
		b = append(b, "series"...)
		if l.series.fixed {
			b = append(b, "/fixed-v1"...)
		} else if l.series.first != nil {
			b = append(b, "/cycle-v1"...)
			if l.series.retry {
				b = append(b, "/retry"...)
			}
		}
	}
	return binary.BigEndian.AppendUint64(b, seq)
}

func (l *Link) send(ctx context.Context, id byte, p []byte) error {
	if len(p) == 0 || len(p) > Limit {
		return ErrProtocol
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-l.life.Done():
		return io.ErrClosedPipe
	case l.writer <- struct{}{}:
	}
	defer func() { <-l.writer }()
	if err := ctx.Err(); err != nil {
		return err
	}
	// Once a service record starts, finish it even if its caller leaves.
	// Cutting a record in half would also lose the peer and lifecycle stream.
	if id != 0 {
		var finish context.CancelFunc
		ctx, finish = context.WithTimeout(l.life, timeout)
		defer finish()
	}
	deadline, _ := ctx.Deadline()
	if err := l.wire.SetWriteDeadline(deadline); err != nil {
		l.Close()
		return err
	}
	l.sequence++
	if l.sequence > maxSequence {
		l.Close()
		return ErrProtocol
	}
	var plain [2 + Limit]byte
	plain[0], plain[1] = id, byte(len(p))
	copy(plain[2:], p)
	packet := l.aead.Seal(nil, nil, plain[:], l.binding(l.role, l.sequence))
	if id != 0 && id <= byte(len(l.calls)) && l.role == Host {
		l.calls[id-1].sent.Store(true)
	}
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		l.wire.SetWriteDeadline(time.Now())
		close(interrupted)
	})
	// Advertise credit only after acquiring the shared writer.
	if slot := int(id&0xf) - 1; slot >= 0 && slot < len(l.calls) {
		f := &l.calls[slot].flow
		switch id & 0xf0 {
		case dataFrame:
			f.expect.Store(wantAck)
		case ackFrame:
			f.expect.Store(wantBody)
		case endFrame:
			if l.role == Host {
				f.expect.Store(wantBody)
			}
		}
	}
	if id == seriesFrame || id == firstSeriesFrame {
		if s := l.serial(id & 0xf); s != nil {
			s.grant(l.role, p[0])
		}
	}
	n, err := l.wire.Write(packet)
	if !stop() {
		<-interrupted
	}
	if err == nil && n != len(packet) {
		err = io.ErrShortWrite
	}
	if err != nil {
		l.Close()
	}
	return err
}

func (l *Link) readLoop() {
	cleanEOF := false
	defer func() { l.close(!cleanEOF) }()
	var seen, cancelled [2]bool
	packet := make([]byte, 2+Limit+l.aead.Overhead())
	for seq := uint64(1); seq <= maxSequence; seq++ {
		// Idle sessions need no heartbeat. Bound the rest of a started record.
		if l.wire.SetReadDeadline(time.Time{}) != nil {
			return
		}
		if _, err := io.ReadFull(l.wire, packet[:1]); err != nil {
			cleanEOF = err == io.EOF
			return
		}
		if l.wire.SetReadDeadline(time.Now().Add(timeout)) != nil {
			return
		}
		if _, err := io.ReadFull(l.wire, packet[1:]); err != nil {
			return
		}
		b, err := l.aead.Open(nil, nil, packet, l.binding(Host+Guest-l.role, seq))
		if err != nil || b[1] == 0 || b[1] > Limit {
			return
		}
		p := b[2 : 2+int(b[1])]
		if b[0] == 0 {
			l.pipeMu.Lock()
			err := l.feed.SetWriteDeadline(time.Now().Add(timeout))
			l.pipeMu.Unlock()
			if err != nil {
				return
			}
			if _, err := l.feed.Write(p); err != nil {
				return
			}
			continue
		}
		kind := b[0] & 0xf0
		i := int(b[0]&0xf) - 1
		if i < 0 || i >= len(seen) {
			return
		}
		if s := l.serial(byte(i + 1)); s != nil && kind != cancelFlag {
			if b[0] != seriesID(byte(i+1)) || cancelled[i] || !s.deliver(l.calls[i].in, p) {
				return
			}
			seen[i] = true
			continue
		}
		if kind == cancelFlag {
			if l.role != Guest || !seen[i] || cancelled[i] || len(p) != 1 || p[0] != 0 {
				return
			}
			cancelled[i] = true
			l.calls[i].cancel()
			continue
		}
		f := &l.calls[i].flow
		if kind != 0 && kind != openFrame {
			if cancelled[i] || !f.active.Load() || !f.deliver(kind, p) {
				return
			}
			continue
		}
		if kind == openFrame {
			if l.role != Guest || seen[i] {
				return
			}
			f.active.Store(true)
			f.expect.Store(wantBody)
		}
		if seen[i] || (l.role == Host && (!l.calls[i].sent.Load() || f.active.Load())) {
			return
		}
		seen[i] = true
		// A slot receives at most one message. A slow service can never
		// fill another slot or prevent the next lifecycle message.
		l.calls[i].in <- p
	}
}

func (l *Link) claim(id byte, role Role) error {
	if l.serial(id) != nil || l.role != role || id < 1 || int(id) > len(l.calls) || l.calls[id-1].used.Swap(true) {
		return ErrProtocol
	}
	return nil
}

func (l *Link) wait(ctx context.Context, id byte) ([]byte, error) {
	select {
	case <-l.calls[id-1].remote.Done():
		// A series can be retired while the guest waits for the next
		// request. Closing the link also cancels every remote context.
		if l.life.Err() != nil {
			return nil, io.ErrClosedPipe
		}
		return nil, context.Canceled
	case <-ctx.Done():
		return nil, ctx.Err()
	case p := <-l.calls[id-1].in:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		select {
		case <-l.life.Done():
			return nil, io.ErrClosedPipe
		default:
			return p, nil
		}
	}
}

// Call sends one request in slot 1 or 2. Cancellation consumes the slot.
// An interrupted write has an uncertain outcome and must not be replayed.
func (l *Link) Call(ctx context.Context, id byte, p []byte) ([]byte, error) {
	return l.callRoute(ctx, id, Route{}, p)
}

func (l *Link) callRoute(ctx context.Context, id byte, r Route, p []byte) ([]byte, error) {
	if s := l.serial(id); s != nil && l.role == Host {
		var reply []byte
		err := s.turn(r, func(n byte) error {
			data, err := seriesPayload(n, p)
			if err != nil {
				return err
			}
			reply, err = l.call(ctx, id, seriesID(id), data)
			return err
		})
		return reply, err
	}
	if err := l.claim(id, Host); err != nil {
		return nil, err
	}
	return l.call(ctx, id, id, p)
}

func (l *Link) call(ctx context.Context, id, frame byte, p []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := l.send(ctx, frame, p); err != nil {
		// A cancelled wait for the writer leaves the guest between
		// turns. Only a prior completed request permits a cancellation.
		if (frame == seriesFrame || frame == firstSeriesFrame) && p[0] > 1 && ctx.Err() != nil && l.life.Err() == nil {
			l.notifyCancel(id)
		}
		return nil, err
	}
	reply, err := l.wait(ctx, id)
	if err != nil && ctx.Err() != nil {
		l.notifyCancel(id)
		return nil, ctx.Err()
	}
	return reply, err
}

func (l *Link) notifyCancel(id byte) {
	// At most one notification per slot. A blocked wire cannot hold
	// the caller past its deadline.
	go func() {
		// A timeout waiting for the writer leaves the wire intact.
		// send closes the link itself if an actual write fails.
		if err := l.send(l.life, id|cancelFlag, []byte{0}); err != nil && !errors.Is(err, context.DeadlineExceeded) {
			l.Close()
		}
	}()
}

// Respond runs the trusted handler once. The handler must honor ctx.
func (l *Link) Respond(ctx context.Context, id byte, handle func(context.Context, []byte) ([]byte, error)) error {
	return l.respondRoute(ctx, id, Route{}, handle)
}

func (l *Link) respondRoute(ctx context.Context, id byte, r Route, handle func(context.Context, []byte) ([]byte, error)) error {
	if handle == nil {
		return ErrProtocol
	}
	if s := l.serial(id); s != nil && l.role == Guest {
		return s.turn(r, func(n byte) error {
			return l.serve(ctx, id, false, func(ctx context.Context, p []byte) error {
				out, err := handle(ctx, p)
				if err != nil {
					return err
				}
				data, err := seriesPayload(n, out)
				if err != nil {
					return err
				}
				return l.send(ctx, seriesID(id), data)
			})
		})
	}
	return l.handle(ctx, id, false, func(ctx context.Context, p []byte) error {
		out, err := handle(ctx, p)
		if err != nil {
			return err
		}
		return l.send(ctx, id, out)
	})
}

func (l *Link) handle(ctx context.Context, id byte, streaming bool, run func(context.Context, []byte) error) error {
	if err := l.claim(id, Guest); err != nil {
		return err
	}
	return l.serve(ctx, id, streaming, run)
}

func (l *Link) serve(ctx context.Context, id byte, streaming bool, run func(context.Context, []byte) error) error {
	// An idle guest has no application deadline until the request arrives.
	p, err := l.wait(ctx, id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	remote := l.calls[id-1].remote
	stop := context.AfterFunc(remote, cancel)
	defer stop()
	if remote.Err() != nil {
		return context.Canceled
	}
	if l.calls[id-1].flow.active.Load() != streaming {
		return ErrProtocol
	}
	return run(ctx, p)
}
