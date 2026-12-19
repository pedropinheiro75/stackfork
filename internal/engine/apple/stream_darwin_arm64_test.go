//go:build enginevm

package apple

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

const closedAfterPrefix = -2

func TestClientDisconnect(t *testing.T) { runCold(t, probe.ClientClose) }
func TestGuestHTTPStream(t *testing.T)  { runCold(t, probe.RoundTrip) }

func payload(token string) io.Reader {
	var body strings.Builder
	for i := range probe.Chunks {
		body.WriteString(probe.Chunk(token, i))
	}
	return strings.NewReader(body.String())
}

func verifyStream(r io.Reader, token string) bool {
	var b [probe.Size]byte
	for i := range probe.Chunks {
		if _, err := io.ReadFull(r, b[:]); err != nil || string(b[:]) != probe.Chunk(token, probe.Chunks-1-i) {
			return false
		}
	}
	n, err := r.Read(b[:])
	return n == 0 && err == io.EOF
}

func (g *readiness) stream(ctx context.Context, c net.Conn, id byte, token string, r *http.Request) {
	if g.mode == probe.ClientClose {
		// One bodyless request per connection. When the browser leaves,
		// the reverse proxy closes its upstream socket.
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		go func() {
			var b [1]byte
			// Extra data or EOF both terminate this single-request socket.
			_, _ = c.Read(b[:])
			cancel()
		}()
	}
	err := g.link.Exchange(ctx, id, []byte(token), func(ctx context.Context, s *relay.Stream) error {
		// Bound host socket I/O to the same budget as the relay.
		deadline, _ := ctx.Deadline()
		if err := c.SetDeadline(deadline); err != nil {
			return err
		}
		if g.mode == probe.UploadClose {
			var prefix [4]byte
			if _, err := io.ReadFull(r.Body, prefix[:]); err != nil {
				return err
			}
			if string(prefix[:]) != "part" {
				return relay.ErrProtocol
			}
			if err := s.Send(prefix[:]); err != nil {
				return err
			}
			close(g.accepted)
			n, err := r.Body.Read(prefix[:])
			if n == 0 && errors.Is(err, io.ErrUnexpectedEOF) {
				g.truncated.Store(true)
				return io.ErrUnexpectedEOF
			}
			return relay.ErrProtocol
		}
		if g.mode == probe.RoundTrip {
			var chunk [probe.Size]byte
			for i := range probe.Chunks {
				if _, err := io.ReadFull(r.Body, chunk[:]); err != nil {
					return err
				}
				if string(chunk[:]) != probe.Chunk(token, i) {
					return relay.ErrProtocol
				}
				if err := s.Send(chunk[:]); err != nil {
					return err
				}
			}
		}
		if err := s.Finish(); err != nil {
			return err
		}
		started := false
		return s.Receive(func(p []byte) error {
			if !started {
				if _, err := io.WriteString(c, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n"); err != nil {
					return err
				}
				started = true
			}
			_, err := fmt.Fprintf(c, "%x\r\n%s\r\n", len(p), p)
			return err
		})
	})
	if err == nil {
		io.WriteString(c, "0\r\n\r\n")
	}
}

func TestUploadDisconnect(t *testing.T) { runCold(t, probe.UploadClose) }

func (g *readiness) clientLeaves() bool {
	return g.mode == probe.ClientClose || g.mode == probe.UploadClose
}

// Send a prefix through the actual proxy. Close only after the guest
// service has consumed it and the relay has returned the credit.
func (g *readiness) abortUpload(ctx context.Context, path string) int {
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp4", g.addr)
	if err != nil {
		return -1
	}
	defer c.Close()
	deadline, _ := ctx.Deadline()
	if c.SetDeadline(deadline) != nil {
		return -1
	}
	if _, err := fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: api.localhost\r\nContent-Length: 8\r\nConnection: close\r\n\r\npart", path); err != nil {
		return -1
	}
	select {
	case <-ctx.Done():
		return -1
	case <-g.accepted:
		return closedAfterPrefix
	}
}
