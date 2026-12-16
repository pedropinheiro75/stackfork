// Package control carries lifecycle messages over one private host/guest
// connection per boot. It authenticates frames but provides no secrecy.
// Only fixed-size, non-sensitive status and shutdown messages belong here.
package control

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"

	"time"
)

// Key is freshly generated for each boot and passed to init in private memory.
type Key [32]byte

func NewKey() Key {
	var k Key
	rand.Read(k[:])
	return k
}

type Status struct {
	Running     uint32
	MemoryBytes uint64
}

const (
	version   = 1
	status    = 1
	shutdown  = 2
	request   = 1
	response  = 2
	frameSize = 24
	maxWait   = 10 * time.Second
)

var ErrProtocol = errors.New("invalid engine control message")

type session struct {
	conn     Stream
	key      Key
	sequence uint64
}

// Client serializes commands. A failed exchange closes the connection.
// Callers must reconcile state before opening a new session.
type Client struct {
	session
	slot chan struct{}
}

func Connect(ctx context.Context, conn Stream, key Key) (*Client, error) {
	s := session{conn: conn}
	if err := s.handshake(ctx, key, true); err != nil {
		conn.Close()
		return nil, err
	}
	c := &Client{session: s, slot: make(chan struct{}, 1)}
	// A signed round trip proves that both peers hold the boot key.
	if _, err := c.Status(ctx); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Client) Close() error { return c.conn.Close() }

func (c *Client) Status(ctx context.Context) (Status, error) { return c.call(ctx, status) }

func (c *Client) Shutdown(ctx context.Context) error {
	_, err := c.call(ctx, shutdown)
	return err
}

func (c *Client) call(ctx context.Context, op byte) (Status, error) {
	select {
	case c.slot <- struct{}{}:
		defer func() { <-c.slot }()
	case <-ctx.Done():
		return Status{}, ctx.Err()
	}
	var result Status
	err := c.exchange(ctx, func() error {
		c.sequence++
		if err := c.write(request, op, Status{}); err != nil {
			return err
		}
		got, data, err := c.read(response)
		if err != nil {
			return err
		}
		if got != op {
			return ErrProtocol
		}
		result = data
		return nil
	})
	if err != nil || op == shutdown {
		c.Close()
	}
	return result, err
}

// Serve returns nil only after an authenticated shutdown request and its
// acknowledgement. EOF, invalid messages and cancellation are failures.
// The caller decides how to shut down or recover the guest.
func Serve(ctx context.Context, conn Stream, key Key, snapshot func() Status) error {
	defer conn.Close()
	s := session{conn: conn}
	if err := s.handshake(ctx, key, false); err != nil {
		return err
	}
	for {
		var op byte
		err := s.withDeadline(ctx, s.sequence == 0, func() error {
			s.sequence++
			command, data, err := s.read(request)
			if err != nil {
				return err
			}
			if data != (Status{}) || s.sequence == 1 && command != status {
				return ErrProtocol
			}
			op = command
			return s.write(response, op, snapshot())
		})
		if err != nil || op == shutdown {
			return err
		}
	}
}

// Derive a different MAC key on every connection, even if a guest retries.
// Both peers contribute a nonce. The ordered transcript binds the roles.
func (s *session) handshake(ctx context.Context, key Key, host bool) error {
	if key == (Key{}) {
		return ErrProtocol
	}
	return s.exchange(ctx, func() error {
		local, peer := NewKey(), Key{}
		send := func() error { return writeAll(s.conn, local[:]) }
		recv := func() error { _, err := io.ReadFull(s.conn, peer[:]); return err }
		first, second := send, recv
		if !host {
			first, second = recv, send
		}
		if err := first(); err != nil {
			return err
		}
		if err := second(); err != nil {
			return err
		}
		if !host {
			local, peer = peer, local
		}
		mac := hmac.New(sha256.New, key[:])
		mac.Write([]byte("stackfork/control/v1"))
		mac.Write(local[:])
		mac.Write(peer[:])
		copy(s.key[:], mac.Sum(nil))
		return nil
	})
}

func (s *session) exchange(ctx context.Context, f func() error) error {
	return s.withDeadline(ctx, true, f)
}

func (s *session) withDeadline(ctx context.Context, bounded bool, f func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := time.Now().Add(maxWait)
	if !bounded {
		deadline = time.Time{}
	}
	if d, ok := ctx.Deadline(); ok && (deadline.IsZero() || d.Before(deadline)) {
		deadline = d
	}
	if err := s.conn.SetDeadline(deadline); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { s.conn.Close() })
	defer stop()
	err := f()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (s *session) write(direction, op byte, data Status) error {
	buf := [frameSize + sha256.Size]byte{version, direction, op}
	binary.BigEndian.PutUint64(buf[4:12], s.sequence)
	binary.BigEndian.PutUint32(buf[12:16], data.Running)
	binary.BigEndian.PutUint64(buf[16:24], data.MemoryBytes)
	mac := hmac.New(sha256.New, s.key[:])
	mac.Write(buf[:frameSize])
	copy(buf[frameSize:], mac.Sum(nil))
	return writeAll(s.conn, buf[:])
}

func writeAll(w io.Writer, b []byte) error {
	n, err := w.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

func (s *session) read(direction byte) (byte, Status, error) {
	var b [frameSize + sha256.Size]byte
	// Once authenticated the channel may stay quiet with no heartbeat.
	// Bound the rest of a frame as soon as its first byte arrives.
	if _, err := io.ReadFull(s.conn, b[:1]); err != nil {
		return 0, Status{}, err
	}
	if direction == request && s.sequence > 1 {
		if err := s.conn.SetDeadline(time.Now().Add(maxWait)); err != nil {
			return 0, Status{}, err
		}
	}
	if _, err := io.ReadFull(s.conn, b[1:]); err != nil {
		return 0, Status{}, err
	}
	mac := hmac.New(sha256.New, s.key[:])
	mac.Write(b[:frameSize])
	if !hmac.Equal(b[frameSize:], mac.Sum(nil)) || b[0] != version || b[1] != direction ||
		(b[2] != status && b[2] != shutdown) || b[3] != 0 || s.sequence == 0 || binary.BigEndian.Uint64(b[4:12]) != s.sequence {
		return 0, Status{}, ErrProtocol
	}
	return b[2], Status{Running: binary.BigEndian.Uint32(b[12:16]), MemoryBytes: binary.BigEndian.Uint64(b[16:24])}, nil
}

// Stream accepts deadline-aware files, including a nonblocking vsock, and net.Conn.
type Stream interface {
	io.ReadWriteCloser
	SetDeadline(time.Time) error
}
