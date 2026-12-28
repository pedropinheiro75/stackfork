//go:build enginevm

package apple

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
)

// statusCloseConn records the first write deadline, the one of the reply, as
// its limit.
type statusCloseConn struct{ closeTap }

// The deadline of the request ends long before a slow boot does, so it must
// not become the limit.
func (c *statusCloseConn) SetDeadline(t time.Time) error { return c.Conn.SetDeadline(t) }

func (c *statusCloseConn) SetWriteDeadline(t time.Time) error {
	if c.limit.IsZero() {
		c.limit = t
	}
	return c.Conn.SetWriteDeadline(t)
}

const statusCloseRequest = "GET /only HTTP/1.1\r\nHost: 127.0.0.1:20000\r\n\r\n"

func newStatusCloseOffer() *statusOffer {
	return &statusOffer{host: "127.0.0.1:20000", target: "/only", admitted: make(chan statusVisit, 1)}
}

// The wait ends with the client, after 20 ms or at an earlier deadline. None
// of these ends changes the result.
func TestStatusDemandCloseWait(t *testing.T) {
	for _, tc := range []struct {
		name  string
		again bool
		left  time.Duration // time left for the owner
		slow  time.Duration // time that the write of the reply takes
		took  time.Duration // from the start of the reply
		end   error
	}{
		{"closed", true, time.Minute, 0, 7 * time.Millisecond, io.EOF},
		{"closed after the last visit", false, time.Minute, 0, 7 * time.Millisecond, io.EOF},
		{"open", true, time.Minute, 0, 20 * time.Millisecond, os.ErrDeadlineExceeded},
		{"open after the last visit", false, time.Minute, 0, 20 * time.Millisecond, os.ErrDeadlineExceeded},
		{"owner deadline", false, 5 * time.Millisecond, 0, 5 * time.Millisecond, os.ErrDeadlineExceeded},
		{"reply deadline", false, time.Minute, statusRequestLimit - 5*time.Millisecond, statusRequestLimit, os.ErrDeadlineExceeded},
		{"data", true, time.Minute, 0, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				own, peer := net.Pipe()
				defer peer.Close()
				ctx, cancel := context.WithTimeout(t.Context(), tc.left)
				defer cancel()

				var o statusOffer
				o.busy.Store(true)
				conn := &statusCloseConn{closeTap{Conn: own}}
				visit := statusVisit{conn: conn, done: make(chan struct{})}
				conn.write = func(c net.Conn, p []byte) (int, error) {
					time.Sleep(tc.slow)
					return c.Write(p)
				}
				conn.atWait = func() {
					select {
					case <-visit.done:
						t.Error("released the connection before the wait")
					default:
					}
					if o.busy.Load() == tc.again {
						t.Error("wrong admission during the wait")
					}
				}
				reply, extra := make(chan string, 1), make(chan int, 1)
				done := make(chan struct{})
				defer func() {
					own.Close()
					<-done
				}()
				go func() {
					defer close(done)
					got := make([]byte, len(demandVerified))
					n, _ := io.ReadFull(peer, got)
					reply <- string(got[:n])
					switch {
					case tc.end == io.EOF:
						time.Sleep(tc.took)
						peer.Close()
					case tc.name == "data":
						n, _ := peer.Write([]byte(statusCloseRequest))
						extra <- n
					}
				}()

				start := time.Now()
				if err := o.finish(ctx, visit, nil, tc.again); err != nil {
					t.Fatal("the wait changed the result", err)
				}
				took := time.Since(start)
				if got := <-reply; got != demandVerified {
					t.Fatalf("got reply %q", got)
				}
				conn.checkWaited(t, tc.end)
				if took != tc.took {
					t.Fatalf("released after %s, want %s", took, tc.took)
				}
				checkReleased(t, visit)
				if tc.name == "data" {
					own.Close()
					if n := <-extra; n != 1 {
						t.Fatal("read more than one byte", n)
					}
				}
			})
		})
	}
}

// The boot runs between the request and the reply. The reply gets its own
// deadline, and the wait counts from the reply, not from the request.
func TestStatusDemandCloseLateReply(t *testing.T) {
	for _, tc := range []struct {
		name string
		boot time.Duration
	}{
		{"just before the request limit", statusRequestLimit - 10*time.Millisecond},
		{"after the request limit", 2 * statusRequestLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				own, peer := net.Pipe()
				ctx, cancel := context.WithCancel(t.Context())
				o := newStatusCloseOffer()
				conn := &statusCloseConn{closeTap{Conn: own}}
				// net.Pipe refuses a new deadline once its peer has closed.
				conn.atWait = func() { peer.Close() }
				served, asked := make(chan struct{}), make(chan struct{})
				// Join both goroutines, also after a failed check.
				defer func() {
					cancel()
					own.Close()
					peer.Close()
					<-served
					<-asked
				}()
				go func() {
					defer close(served)
					o.serve(ctx, forward.Route{}, conn)
				}()
				reply := make(chan string, 1)
				go func() {
					defer close(asked)
					_, _ = io.WriteString(peer, statusCloseRequest)
					got := make([]byte, len(demandVerified))
					n, _ := io.ReadFull(peer, got)
					reply <- string(got[:n])
				}()

				var visit statusVisit
				select {
				case visit = <-o.admitted:
				case <-served:
					t.Fatal("refused the request")
				}
				time.Sleep(tc.boot)
				start := time.Now()
				if err := o.finish(ctx, visit, nil, false); err != nil {
					t.Fatal(err)
				}
				if took := time.Since(start); took != 0 {
					t.Fatal("still waited after the client closed", took)
				}
				if got := <-reply; got != demandVerified {
					t.Fatalf("got reply %q", got)
				}
				if left := conn.limit.Sub(start); left != statusRequestLimit {
					t.Errorf("recorded a limit %s after the start of the reply, want %s", left, statusRequestLimit)
				}
				conn.checkWaited(t, io.EOF)
				if left := conn.until.Sub(start); left != 20*time.Millisecond {
					t.Fatalf("offered the client %s, want 20ms", left)
				}
				checkReleased(t, visit)
			})
		})
	}
}

// The reply is complete by the time of the wait. An owner that ends then keeps
// the result, and the wait does not get longer.
func TestStatusDemandCloseInterrupted(t *testing.T) {
	for _, name := range []string{"canceled owner", "closed port"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				own, peer := net.Pipe()
				defer peer.Close()
				defer own.Close()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				conn := &statusCloseConn{closeTap{Conn: own}}
				conn.write = func(_ net.Conn, p []byte) (int, error) { return len(p), nil }
				limit := 20 * time.Millisecond
				conn.atWait = cancel
				if name == "closed port" {
					// A port that closes also closes its connections.
					limit = 0
					conn.atWait = func() { own.Close() }
				}
				var o statusOffer
				visit := statusVisit{conn: conn, done: make(chan struct{})}
				start := time.Now()
				if err := o.finish(ctx, visit, nil, false); err != nil {
					t.Fatal("the wait changed the result", err)
				}
				if took := time.Since(start); took > limit {
					t.Fatal("held the owner for", took)
				}
				if len(conn.reads) != 1 {
					t.Fatal("expected one wait", conn.reads)
				}
				checkReleased(t, visit)
			})
		})
	}
}

// Without a whole verified reply there is nothing to wait for.
func TestStatusDemandCloseNoWait(t *testing.T) {
	errRead, errWrite := errors.New("failed read"), errors.New("failed write")
	for _, tc := range []struct {
		name          string
		failure, want error
		write         func(cancel func(), c net.Conn, p []byte) (int, error)
	}{
		{"failed boot", errRead, errRead, func(_ func(), _ net.Conn, p []byte) (int, error) { return len(p), nil }},
		{"failed write", nil, errWrite, func(func(), net.Conn, []byte) (int, error) { return 0, errWrite }},
		{"short write", nil, io.ErrShortWrite, func(_ func(), _ net.Conn, p []byte) (int, error) { return len(p) - 1, io.ErrShortWrite }},
		{"short write without an error", nil, nil, func(_ func(), _ net.Conn, p []byte) (int, error) { return len(p) - 1, nil }},
		{"late error", nil, errWrite, func(_ func(), _ net.Conn, p []byte) (int, error) { return len(p), errWrite }},
		// Nobody reads the pipe, so only the deadline of the reply ends this.
		{"expired write", nil, os.ErrDeadlineExceeded, func(_ func(), c net.Conn, p []byte) (int, error) { return c.Write(p) }},
		{"canceled write", nil, context.Canceled, func(cancel func(), _ net.Conn, p []byte) (int, error) {
			cancel()
			return len(p), nil
		}},
		{"canceled before the reply", nil, context.Canceled, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				own, peer := net.Pipe()
				defer peer.Close()
				defer own.Close()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				conn := &statusCloseConn{closeTap{Conn: own}}
				conn.write = func(c net.Conn, p []byte) (int, error) {
					if tc.write == nil {
						t.Error("a canceled owner replied")
						return 0, errWrite
					}
					return tc.write(cancel, c, p)
				}
				if tc.write == nil {
					cancel()
				}
				var o statusOffer
				visit := statusVisit{conn: conn, done: make(chan struct{})}
				start := time.Now()
				if err := o.finish(ctx, visit, tc.failure, false); !errors.Is(err, tc.want) {
					t.Fatalf("got result %v, want %v", err, tc.want)
				}
				var limit time.Duration
				if tc.name == "expired write" {
					limit = statusRequestLimit
				}
				if took := time.Since(start); took != limit {
					t.Fatalf("released after %s, want %s", took, limit)
				}
				conn.checkNoWait(t)
				checkReleased(t, visit)
			})
		})
	}
}

// A refused request gets its reply and the close at once.
func TestStatusDemandCloseRefused(t *testing.T) {
	for _, tc := range []struct {
		name, request, want string
		busy                bool
	}{
		{"path", "GET / HTTP/1.1\r\nHost: 127.0.0.1:20000\r\n\r\n", demandMissing, false},
		{"head", "HEAD /only HTTP/1.1\r\nHost: 127.0.0.1:20000\r\n\r\n", demandMissing, false},
		{"more input", statusCloseRequest + "x", demandMissing, false},
		{"busy", statusCloseRequest, demandBusy, true},
		{"malformed", "hello\r\n\r\n", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				own, peer := net.Pipe()
				defer peer.Close()
				defer own.Close()
				o := newStatusCloseOffer()
				o.busy.Store(tc.busy)
				reply := make(chan string, 1)
				go func() {
					// The handler reads the whole request at once.
					_, _ = io.WriteString(peer, tc.request)
					got, _ := io.ReadAll(peer)
					reply <- string(got)
				}()
				conn := &statusCloseConn{closeTap{Conn: own}}
				start := time.Now()
				o.serve(t.Context(), forward.Route{}, conn)
				if took := time.Since(start); took != 0 {
					t.Fatal("held a refused request for", took)
				}
				own.Close()
				if got := <-reply; got != tc.want {
					t.Fatalf("got reply %q, want %q", got, tc.want)
				}
				conn.checkNoWait(t)
				if len(o.admitted) != 0 || o.busy.Load() != tc.busy {
					t.Fatal("a refused request changed the offer")
				}
			})
		})
	}
}

// The next visit enters while the owner still waits for the previous client.
// It is the only one, and the last visit admits nobody.
func TestStatusDemandCloseAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := newStatusCloseOffer()
		// Each client reads exactly the reply and keeps its connection open.
		ask := func(want string) (net.Conn, <-chan string) {
			own, peer := net.Pipe()
			t.Cleanup(func() { peer.Close() })
			go func() {
				defer own.Close()
				o.serve(t.Context(), forward.Route{}, own)
			}()
			reply := make(chan string, 1)
			go func() {
				_, _ = io.WriteString(peer, statusCloseRequest)
				got := make([]byte, len(want))
				n, _ := io.ReadFull(peer, got)
				reply <- string(got[:n])
			}()
			return peer, reply
		}

		client, first := ask(demandVerified)
		visit := <-o.admitted
		start, result := time.Now(), make(chan error, 1)
		go func() { result <- o.finish(t.Context(), visit, nil, true) }()
		if got := <-first; got != demandVerified {
			t.Fatalf("first visit got %q", got)
		}
		_, second := ask(demandVerified)
		synctest.Wait()
		select {
		case err := <-result:
			t.Fatal("did not wait for the client", err)
		default:
		}
		if len(o.admitted) != 1 {
			t.Fatal("refused the next visit during the wait")
		}
		_, third := ask(demandBusy)
		if got := <-third; got != demandBusy {
			t.Fatalf("a second request during the wait got %q", got)
		}
		client.Close()
		if err := <-result; err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); took != 0 {
			t.Fatal("still waited after the client closed", took)
		}

		if err := o.finish(t.Context(), <-o.admitted, nil, false); err != nil {
			t.Fatal(err)
		}
		if got := <-second; got != demandVerified {
			t.Fatalf("second visit got %q", got)
		}
		_, late := ask(demandBusy)
		if got := <-late; got != demandBusy || len(o.admitted) != 0 {
			t.Fatalf("a request after the last visit got %q", got)
		}
	})
}

// statusClosePort taps every connection of its port. The channel served needs
// room for every tap.
type statusClosePort struct {
	demandPort
	next, served chan *statusCloseConn
}

func (p statusClosePort) Activate(route forward.Route, serve forward.Handler) error {
	return p.demandPort.Activate(route, func(ctx context.Context, route forward.Route, c net.Conn) {
		var conn *statusCloseConn
		select {
		case conn = <-p.next:
		case <-ctx.Done():
			// An extra connection has no tap. The port waits for this handler
			// before it closes.
			return
		}
		conn.Conn = c
		serve(ctx, route, conn)
		p.served <- conn
	})
}

// statusCloseHandler is a port that only keeps its handler.
type statusCloseHandler struct {
	demandPort
	serve forward.Handler
}

func (p *statusCloseHandler) Activate(_ forward.Route, serve forward.Handler) error {
	p.serve = serve
	return nil
}

// A port that closes cancels its handlers and waits for all of them. One that
// still waits for a tap must return too.
func TestStatusDemandCloseNoTap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		own, peer := net.Pipe()
		defer peer.Close()
		defer own.Close()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		next, served := make(chan *statusCloseConn, 1), make(chan *statusCloseConn, 1)
		var inner statusCloseHandler
		reached := false
		err := statusClosePort{&inner, next, served}.Activate(forward.Route{}, func(context.Context, forward.Route, net.Conn) {
			reached = true
		})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			inner.serve(ctx, forward.Route{}, own)
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("did not wait for a tap")
		default:
		}

		cancel()
		synctest.Wait()
		select {
		case <-done:
		default:
			// Only a tap can release this handler now. Join it before the
			// test fails.
			next <- &statusCloseConn{}
			<-done
			t.Fatal("a canceled handler still waited for a tap")
		}
		if reached || len(served) != 0 {
			t.Fatal("served a connection without a tap", reached, len(served))
		}
	})
}

// Clients that close first and one that reads until EOF each use one visit of
// the same owner. This does not test how soon the port can be bound again.
func TestStatusDemandCloseVisits(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	before := r.evidence(t)
	const visits = 3
	next, served := make(chan *statusCloseConn, 1), make(chan *statusCloseConn, visits)
	d := r.demand()
	d.visits = visits
	d.reserve = func(service forward.Service, number int) (demandPort, error) {
		p, err := reserveDemand(service, number)
		if err != nil {
			return nil, err
		}
		return statusClosePort{p, next, served}, nil
	}
	s := startDemand(t, r, d.serve)
	for i := range visits {
		untilEOF := i == 1
		var locked error
		conn := &statusCloseConn{closeTap{patient: !untilEOF}}
		// The owner keeps the source locked, also after the last reply.
		conn.atWait = func() { locked = r.read(t.Context()) }
		next <- conn

		c, err := net.DialTimeout("tcp4", s.host, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if err := c.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(c, s.request()); err != nil {
			t.Fatal(err)
		}
		got, end := make([]byte, len(demandVerified)), io.EOF
		if untilEOF {
			got, err = io.ReadAll(c)
			end = os.ErrDeadlineExceeded
		} else {
			_, err = io.ReadFull(c, got)
		}
		if err != nil || string(got) != demandVerified {
			t.Fatalf("visit %d got %q: %v", i+1, got, err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-served:
		case <-time.After(30 * time.Second):
			t.Fatal("the connection was not released")
		}
		conn.checkWaited(t, end)
		if !errors.Is(locked, syscall.EWOULDBLOCK) {
			t.Fatal("expected a locked source during the wait", locked)
		}
		r.checkIdle(t, i+1)
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	if _, err := exchange(s.host, s.request()); err == nil {
		t.Fatal("still listening after the last visit")
	}
	r.checkStored(t, r.entry)
	if r.evidence(t) != before {
		t.Fatal("a visit changed the preparation")
	}
}
