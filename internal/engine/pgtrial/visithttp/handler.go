// Package visithttp serves the trusted counter trial on a reserved host port.
package visithttp

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
)

// New binds one generation to its last confirmed count. Only an admitted
// request may ask the owner to wake the guest and call VisitJSON. The owner
// must honor the deadline and never retry. Drain the route before Stop.
// A failure requires retirement and reconciliation.
func New(port *forward.Port, route forward.Route, prior int64, visit func(context.Context) ([]byte, error)) (forward.Handler, *Session, error) {
	if port == nil || route.Service != port.Service() || route.Generation == 0 || prior < 0 || visit == nil {
		return nil, nil, forward.ErrRoute
	}
	address := port.Address()
	session := newSession(prior)
	serve := func(ctx context.Context, current forward.Route, conn net.Conn) {
		if current != route || conn.LocalAddr().String() != address || ctx.Err() != nil {
			return
		}
		if conn.SetDeadline(time.Now().Add(2*time.Second)) != nil {
			return
		}
		if !admit(conn, address) {
			reply(conn, http.StatusBadRequest, nil)
			return
		}
		until := time.Now().Add(8 * time.Second)
		if conn.SetDeadline(until) != nil || ctx.Err() != nil {
			return
		}
		next, code := session.begin()
		if code != http.StatusOK {
			reply(conn, code, nil)
			return
		}
		call, cancel := context.WithDeadline(ctx, until)
		defer cancel()
		body, err := visit(call)
		if err != nil || call.Err() != nil || string(body) != fmt.Sprintf(`{"visits":%d}`, next) {
			session.finish(false)
			reply(conn, http.StatusBadGateway, nil)
			return
		}
		session.finish(reply(conn, http.StatusOK, body))
	}
	return serve, session, nil
}

// Read only one bounded header. Never drain a body or reuse the connection.
func admit(conn net.Conn, address string) bool {
	in := bufio.NewReader(io.LimitReader(conn, 8192))
	r, err := http.ReadRequest(in)
	if err != nil || r.Proto != "HTTP/1.1" || r.Method != http.MethodPost ||
		r.Host != address || r.RequestURI != "/" || r.Body != http.NoBody ||
		in.Buffered() != 0 || !slices.Equal(r.Header.Values("X-Stackfork-Visit"), []string{"1"}) {
		return false
	}
	for name := range r.Header {
		switch name {
		case "X-Stackfork-Visit", "User-Agent", "Accept", "Accept-Encoding":
		case "Content-Length":
			if r.Header.Get(name) != "0" {
				return false
			}
		case "Connection":
			if !slices.Equal(r.Header.Values(name), []string{"close"}) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func reply(conn net.Conn, status int, body []byte) bool {
	data := fmt.Appendf(nil, "HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nCache-Control: no-store\r\nConnection: close\r\nContent-Length: %d\r\n\r\n%s",
		status, http.StatusText(status), len(body), body)
	n, err := conn.Write(data)
	return n == len(data) && err == nil
}
