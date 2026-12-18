package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"time"
)

// The service flushes only part of its promised body. The second
// call may continue once the guest client has read that prefix.
type pausedResponse struct {
	read   chan struct{}
	closed chan struct{}
}

var errInterrupted = errors.New("guest read interrupted by shutdown")

func (p *pausedResponse) serve(w http.ResponseWriter, r *http.Request) {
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

func (p *pausedResponse) readPrefix(ctx context.Context, r io.Reader) error {
	var prefix [4]byte
	if _, err := io.ReadFull(r, prefix[:]); err != nil || string(prefix[:]) != "part" {
		return errors.New("missing HTTP prefix")
	}
	close(p.read)
	n, err := r.Read(prefix[:])
	if n != 0 || !errors.Is(err, net.ErrClosed) || ctx.Err() != context.Canceled {
		return errors.New("unexpected end of partial response")
	}
	return errInterrupted
}

func (p *pausedResponse) check(err, closeErr error) error {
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
