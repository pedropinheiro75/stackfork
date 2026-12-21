package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// The second call can proceed only after the guest client or server
// reads a prefix of the body and still expects more bytes.
type pausedExchange struct {
	awaitPrefix atomic.Bool
	upload      bool
	read        chan struct{}
	closed      chan struct{}
}

var errInterrupted = errors.New("guest read interrupted by shutdown")

func (p *pausedExchange) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Length", "8")
	if _, err := io.WriteString(w, "part"); err != nil {
		return
	}
	if http.NewResponseController(w).Flush() != nil {
		return
	}
	select {
	case <-r.Context().Done():
		close(p.closed)
	case <-time.After(2 * time.Second):
	}
}

func (p *pausedExchange) readPrefix(ctx context.Context, r io.Reader, stream *relay.Stream) error {
	var prefix [4]byte
	if _, err := io.ReadFull(r, prefix[:]); err != nil || string(prefix[:]) != "part" {
		return errors.New("missing HTTP prefix")
	}
	close(p.read)
	if stream != nil {
		if err := stream.Send(prefix[:]); err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
	}
	n, err := r.Read(prefix[:])
	if n != 0 || !errors.Is(err, net.ErrClosed) || ctx.Err() != context.Canceled {
		return errors.New("unexpected end of partial response")
	}
	return errInterrupted
}

func (p *pausedExchange) check(err, closeErr error) error {
	if err != errInterrupted {
		return errors.New("missing interrupted read")
	}
	// Require the server to observe the client close before server teardown.
	select {
	case <-p.closed:
		return closeErr
	case <-time.After(time.Second):
		return errors.New("guest handler still waiting")
	}
}

// Deliberately leave the second half of the fixed request body unsent.
// The server must see truncation, never a complete or timed-out upload.
func (p *pausedExchange) sendUpload(ctx context.Context, c net.Conn) error {
	const request = "POST /upload HTTP/1.1\r\nHost: api\r\nContent-Length: 8\r\nConnection: close\r\n\r\npart"
	if n, err := io.WriteString(c, request); err != nil || n != len(request) {
		return errors.New("incomplete upload setup")
	}
	var b [1]byte
	n, err := c.Read(b[:])
	if n != 0 || !errors.Is(err, net.ErrClosed) || ctx.Err() != context.Canceled {
		return errors.New("unexpected upload reply")
	}
	return errInterrupted
}

func (p *pausedExchange) receiveUpload(r *http.Request) {
	if r.ContentLength != 8 {
		return
	}
	var buffer [4]byte
	if _, err := io.ReadFull(r.Body, buffer[:]); err != nil || string(buffer[:]) != "part" {
		return
	}
	close(p.read)
	if n, err := io.ReadFull(r.Body, buffer[:]); n == 0 && errors.Is(err, io.ErrUnexpectedEOF) {
		close(p.closed)
	}
}
