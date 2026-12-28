//go:build enginevm

package apple

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// pairDemandSite is a pairSite whose URLs take visits in any order. boots counts
// the calls that would each start one guest.
type pairDemandSite struct {
	*pairSite
	boots atomic.Int32
	boot  func(context.Context) error // the work of one visit, if set
}

func newPairDemandSite(t *testing.T) *pairDemandSite {
	t.Helper()
	return &pairDemandSite{pairSite: newPairSite(t)}
}

func (s *pairDemandSite) read(ctx context.Context) error {
	s.boots.Add(1)
	if s.boot != nil {
		return s.boot(ctx)
	}
	return nil
}

// start serves in the background and splits the only publication.
func (s *pairDemandSite) start(t *testing.T, visits int, limit time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	s.cancel = cancel
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.result <- s.demand(ctx, visits, s.read)
	}()
	// Join the owner before the ports go away.
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case err := <-s.result:
		t.Fatal("no publication", err)
	case lines := <-s.sink:
		s.urls = splitPairURLs(t, lines, [2]string{s.ports[0].Address(), s.ports[1].Address()})
	}
}

func (s *pairDemandSite) booted(t *testing.T, want int32) {
	t.Helper()
	if got := s.boots.Load(); got != want {
		t.Fatal("wrong number of boots", got, want)
	}
}

// pairAnswer is the result of one client that runs beside the test.
type pairAnswer struct {
	reply string
	err   error
}

// ask sends callers requests at the same time, in turn to each URL.
func ask(urls [2]*statusServer, callers int) <-chan pairAnswer {
	start, answers := make(chan struct{}), make(chan pairAnswer, callers)
	for i := range callers {
		url := urls[i%len(urls)]
		go func() {
			<-start
			reply, err := exchange(url.host, url.request())
			answers <- pairAnswer{reply, err}
		}()
	}
	close(start)
	return answers
}

// Every number of visits and every order works, and both URLs share the count.
func TestPairDemandServe(t *testing.T) {
	for _, order := range [][]int{{0}, {1}, {1, 1}, {1, 0}, {0, 1, 0}, {1, 1, 0, 1}} {
		t.Run(strings.Trim(strings.ReplaceAll(fmt.Sprint(order), " ", "_"), "[]"), func(t *testing.T) {
			s := newPairDemandSite(t)
			s.start(t, len(order), time.Minute)
			for boots, i := range order {
				refuseCrossed(t, s.urls)
				s.booted(t, int32(boots))
				s.urls[i].expect(t, s.urls[i].request(), pairVerifiedReply)
				s.booted(t, int32(boots+1))
			}
			if err := s.wait(t); err != nil {
				t.Fatal(err)
			}
			// The ports of this test are still open, but no visit is left.
			for _, url := range s.urls {
				url.expect(t, url.request(), demandBusy)
			}
			s.booted(t, int32(len(order)))
		})
	}
}

// Nothing but the exact request may start a guest or use a visit.
func TestPairDemandRequests(t *testing.T) {
	s := newPairDemandSite(t)
	s.start(t, 2, time.Minute)
	for _, url := range s.urls {
		host := "Host: " + url.host + "\r\n"
		get := "GET " + url.target + " HTTP/1.1\r\n" + host
		for name, request := range map[string]string{
			"head":     "HEAD " + url.target + " HTTP/1.1\r\n" + host + "\r\n",
			"post":     "POST " + url.target + " HTTP/1.1\r\n" + host + "Content-Length: 0\r\n\r\n",
			"root":     "GET / HTTP/1.1\r\n" + host + "\r\n",
			"guessed":  "GET /" + strings.Repeat("0", statusPathDigits) + " HTTP/1.1\r\n" + host + "\r\n",
			"query":    "GET " + url.target + "?a=1 HTTP/1.1\r\n" + host + "\r\n",
			"old":      "GET " + url.target + " HTTP/1.0\r\n" + host + "\r\n",
			"body":     get + "Content-Length: 1\r\n\r\nx",
			"pipeline": get + "\r\n" + get + "\r\n",
			"upgrade":  get + "Connection: Upgrade\r\nUpgrade: websocket\r\n\r\n",
			"prefetch": get + "Sec-Purpose: prefetch\r\n\r\n",
			"purpose":  get + "Purpose: prefetch\r\n\r\n",
		} {
			if got, err := exchange(url.host, request); err != nil || got != demandMissing {
				t.Errorf("%s: %d bytes %v", name, len(got), err)
			}
		}
		if got, _ := exchange(url.host, get+"Sec-Purpose : prefetch\r\n\r\n"); got != "" {
			t.Error("answered a malformed header", len(got))
		}
	}
	refuseCrossed(t, s.urls)
	s.booted(t, 0)
	for _, url := range s.urls {
		url.expect(t, url.request(), pairVerifiedReply)
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err)
	}
	s.booted(t, 2)
}

// Both offers make one admission decision, whichever URL each caller has. No
// caller may block, because a handler holds the lock at that time.
func TestPairDemandAdmission(t *testing.T) {
	first := &statusOffer{host: "127.0.0.1:20000", target: "/first", admitted: make(chan statusVisit, 1)}
	second := &statusOffer{host: "127.0.0.1:20001", target: "/second", admitted: make(chan statusVisit, 1), first: first}
	for round := range 50 {
		const callers = 32
		start, codes := make(chan struct{}), make(chan int, callers)
		for i := range callers {
			offer := []*statusOffer{first, second}[i%2]
			req, err := http.ReadRequest(bufio.NewReader(strings.NewReader("GET " + offer.target + " HTTP/1.1\r\nHost: " + offer.host + "\r\n\r\n")))
			if err != nil {
				t.Fatal(err)
			}
			go func() {
				<-start
				codes <- offer.enter(req, statusVisit{done: make(chan struct{})})
			}()
		}
		close(start)
		admitted := 0
		for range callers {
			switch code := <-codes; code {
			case http.StatusOK:
				admitted++
			case http.StatusServiceUnavailable:
			default:
				t.Fatal("unexpected code", code)
			}
		}
		if admitted != 1 || len(first.admitted) != 1 || len(second.admitted) != 0 {
			t.Fatal("expected one visit for the owner", round, admitted, len(first.admitted), len(second.admitted))
		}
		<-first.admitted
		first.busy.Store(false)
	}
}

// Only one of the clients that arrive together gets each visit. The others are
// refused while the guest runs, also at the last visit.
func TestPairDemandBusy(t *testing.T) {
	for _, visits := range []int{1, 4} {
		t.Run(fmt.Sprint(visits), func(t *testing.T) {
			s := newPairDemandSite(t)
			release := make(chan struct{})
			s.boot = func(ctx context.Context) error {
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			s.start(t, visits, time.Minute)
			for turn := range visits {
				const callers = 8
				answers := ask(s.urls, callers)
				for range callers - 1 {
					if got := <-answers; got.err != nil || got.reply != demandBusy {
						t.Fatal("expected a busy reply", len(got.reply), got.err)
					}
				}
				// A busy owner gives no hint to a crossed request either.
				refuseCrossed(t, s.urls)
				release <- struct{}{}
				s.booted(t, int32(turn+1))
				if got := <-answers; got.err != nil || got.reply != pairVerifiedReply {
					t.Fatal("expected one verified reply", len(got.reply), got.err)
				}
			}
			if err := s.wait(t); err != nil {
				t.Fatal(err)
			}
			s.booted(t, int32(visits))
		})
	}
}

// pairReplyGate holds every verified reply of a site just before its write and
// again just before the wait for its client. The test decides when each of them
// goes on, so no result depends on the speed of the host.
type pairReplyGate struct {
	test    context.Context // ends every hold after a failed test
	started chan struct{}   // a reply is held before its write
	write   chan pairReplyWrite
	waiting chan struct{} // the write is over and the wait for the client is held
	resume  chan struct{}
}

// pairReplyWrite takes the place of the held write.
type pairReplyWrite func(conn net.Conn, reply []byte) (int, error)

func wholePairReply(conn net.Conn, reply []byte) (int, error) { return conn.Write(reply) }

// holdReplies puts one gate on both ports. Call it before start.
func (s *pairDemandSite) holdReplies(t *testing.T) *pairReplyGate {
	t.Helper()
	g := &pairReplyGate{
		test: t.Context(), started: make(chan struct{}, 1), write: make(chan pairReplyWrite),
		waiting: make(chan struct{}, 1), resume: make(chan struct{}),
	}
	for i, port := range s.ports {
		s.ports[i] = pairGatedPort{port, g}
	}
	return g
}

type pairGatedPort struct {
	pairPort
	gate *pairReplyGate
}

func (p pairGatedPort) Activate(route forward.Route, serve forward.Handler) error {
	return p.pairPort.Activate(route, func(ctx context.Context, route forward.Route, conn net.Conn) {
		serve(ctx, route, &pairGatedConn{Conn: conn, gate: p.gate, expired: make(chan struct{})})
	})
}

type pairGatedConn struct {
	net.Conn
	gate    *pairReplyGate
	replied bool // the held write is over
	expire  sync.Once
	expired chan struct{} // a write deadline in the past ends the held write
}

// SetWriteDeadline drops every future deadline, so only an interruption can end
// a held write before the test does.
func (c *pairGatedConn) SetWriteDeadline(at time.Time) error {
	if at.After(time.Now()) {
		return c.Conn.SetWriteDeadline(time.Time{})
	}
	c.expire.Do(func() { close(c.expired) })
	return c.Conn.SetWriteDeadline(at)
}

func (c *pairGatedConn) Write(p []byte) (int, error) {
	if string(p) != pairVerifiedReply {
		return c.Conn.Write(p)
	}
	c.gate.started <- struct{}{}
	select {
	case write := <-c.gate.write:
		c.replied = true
		return write(c.Conn, p)
	case <-c.expired:
		return 0, os.ErrDeadlineExceeded
	case <-c.gate.test.Done():
		return 0, net.ErrClosed
	}
}

func (c *pairGatedConn) Read(p []byte) (int, error) {
	if c.replied {
		c.gate.waiting <- struct{}{}
		select {
		case <-c.gate.resume:
		case <-c.gate.test.Done():
		}
	}
	return c.Conn.Read(p)
}

// reach waits until the owner gets to one of the two holds.
func (g *pairReplyGate) reach(t *testing.T, hold <-chan struct{}) {
	t.Helper()
	select {
	case <-hold:
	case <-time.After(20 * time.Second):
		t.Fatal("the owner did not get to the held reply")
	}
}

// let ends the held write in this way.
func (g *pairReplyGate) let(t *testing.T, write pairReplyWrite) {
	t.Helper()
	select {
	case g.write <- write:
	case <-time.After(20 * time.Second):
		t.Fatal("the reply was not held any more")
	}
}

// proceed ends the hold before the wait for the client.
func (g *pairReplyGate) proceed(t *testing.T) {
	t.Helper()
	select {
	case g.resume <- struct{}{}:
	case <-time.After(20 * time.Second):
		t.Fatal("the owner did not wait for the client any more")
	}
}

// visit sends one request to URL i beside the test.
func (s *pairDemandSite) visit(i int) <-chan pairAnswer {
	return ask([2]*statusServer{s.urls[i], s.urls[i]}, 1)
}

// closed requires that neither URL admits a request.
func (s *pairDemandSite) closed(t *testing.T, boots int32) {
	t.Helper()
	for _, url := range s.urls {
		url.expect(t, url.request(), demandBusy)
	}
	s.booted(t, boots)
}

// A visit lasts until its whole reply is written, so both URLs stay busy while
// the write is blocked. The next visit then enters at once, even if the owner
// still waits for the first client to close.
func TestPairDemandBlockedReply(t *testing.T) {
	for i, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			s := newPairDemandSite(t)
			gate := s.holdReplies(t)
			s.start(t, 2, time.Minute)
			client := s.visit(i)
			gate.reach(t, gate.started)
			s.closed(t, 1)
			gate.let(t, wholePairReply)
			gate.reach(t, gate.waiting)

			// Of two requests, one for each URL, exactly one gets the next visit.
			// It has no guest yet, because the owner is still held.
			next := ask(s.urls, 2)
			if got := <-next; got.err != nil || got.reply != demandBusy {
				t.Fatal("expected a busy reply", len(got.reply), got.err)
			}
			s.closed(t, 1)
			gate.proceed(t)
			if got := <-client; got.err != nil || got.reply != pairVerifiedReply {
				t.Fatal("expected the first verified reply", len(got.reply), got.err)
			}

			// A whole reply to the last visit admits nobody.
			gate.reach(t, gate.started)
			s.closed(t, 2)
			gate.let(t, wholePairReply)
			gate.reach(t, gate.waiting)
			s.closed(t, 2)
			gate.proceed(t)
			if got := <-next; got.err != nil || got.reply != pairVerifiedReply {
				t.Fatal("expected the second verified reply", len(got.reply), got.err)
			}
			if err := s.wait(t); err != nil {
				t.Fatal(err)
			}
			s.closed(t, 2)
		})
	}
}

// Without a whole reply the session ends and neither URL opens again, although
// visits are left.
func TestPairDemandUnsentReply(t *testing.T) {
	errWrite := errors.New("write")
	half := len(pairVerifiedReply) / 2
	for _, tc := range []struct {
		name  string
		write func(cancel func()) pairReplyWrite // the cancellation alone ends the write if nil
		want  error
		reply string // what the client gets
	}{
		{"failed", func(func()) pairReplyWrite {
			return func(net.Conn, []byte) (int, error) { return 0, errWrite }
		}, errWrite, ""},
		{"short", func(func()) pairReplyWrite {
			return func(conn net.Conn, reply []byte) (int, error) {
				n, err := conn.Write(reply[:half])
				return n, errors.Join(err, errWrite)
			}
		}, errWrite, pairVerifiedReply[:half]},
		{"short_without_an_error", func(func()) pairReplyWrite {
			return func(conn net.Conn, reply []byte) (int, error) { return conn.Write(reply[:half]) }
		}, io.ErrShortWrite, pairVerifiedReply[:half]},
		{"late_error", func(func()) pairReplyWrite {
			return func(conn net.Conn, reply []byte) (int, error) {
				n, err := conn.Write(reply)
				return n, errors.Join(err, errWrite)
			}
		}, errWrite, pairVerifiedReply},
		{"canceled", nil, context.Canceled, ""},
		{"canceled_after_the_write", func(cancel func()) pairReplyWrite {
			return func(conn net.Conn, reply []byte) (int, error) {
				defer cancel()
				return conn.Write(reply)
			}
		}, context.Canceled, pairVerifiedReply},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newPairDemandSite(t)
			gate := s.holdReplies(t)
			s.start(t, 3, time.Minute)
			client := s.visit(1)
			gate.reach(t, gate.started)
			s.closed(t, 1)
			began := time.Now()
			if tc.write == nil {
				s.cancel()
			} else {
				gate.let(t, tc.write(s.cancel))
			}
			if err := s.wait(t); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if elapsed := time.Since(began); elapsed > 5*time.Second {
				t.Fatal("the blocked reply held the owner", elapsed)
			}
			if got := <-client; got.reply != tc.reply {
				t.Fatal("wrong reply for the client", len(got.reply), got.err)
			}
			if len(gate.waiting) != 0 {
				t.Fatal("waited for a client without a whole reply")
			}
			// The ports of this test are still open.
			s.closed(t, 1)
		})
	}
}

func TestPairDemandFailures(t *testing.T) {
	errBoot := errors.New("boot")
	t.Run("failed_boot", func(t *testing.T) {
		s := newPairDemandSite(t)
		s.boot = func(context.Context) error { return errBoot }
		s.start(t, 3, time.Minute)
		s.urls[1].expect(t, s.urls[1].request(), demandFailed)
		if err := s.wait(t); !errors.Is(err, errBoot) {
			t.Fatal("expected the failed boot", err)
		}
		// The visits that are left go away with the failure.
		for _, url := range s.urls {
			url.expect(t, url.request(), demandBusy)
		}
		s.booted(t, 1)
	})
	t.Run("changed_before_visit", func(t *testing.T) {
		s := newPairDemandSite(t)
		s.start(t, 3, time.Minute)
		s.urls[1].expect(t, s.urls[1].request(), pairVerifiedReply)
		s.changed.Store(true)
		s.urls[0].expect(t, s.urls[0].request(), demandFailed)
		if err := s.wait(t); !errors.Is(err, composeplan.ErrIdentity) {
			t.Fatal("expected a changed preparation", err)
		}
		s.booted(t, 1)
	})
	t.Run("changed_during_visit", func(t *testing.T) {
		s := newPairDemandSite(t)
		s.boot = func(context.Context) error {
			s.changed.Store(true)
			return nil
		}
		s.start(t, 1, time.Minute)
		s.urls[0].expect(t, s.urls[0].request(), demandFailed)
		if err := s.wait(t); !errors.Is(err, composeplan.ErrIdentity) {
			t.Fatal("expected a changed preparation", err)
		}
		s.booted(t, 1)
	})
	t.Run("deadline", func(t *testing.T) {
		s := newPairDemandSite(t)
		s.start(t, 2, 2*time.Second)
		s.urls[1].expect(t, s.urls[1].request(), pairVerifiedReply)
		if err := s.wait(t); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("expected the end of the session", err)
		}
		s.booted(t, 1)
	})
	t.Run("canceled_while_idle", func(t *testing.T) {
		s := newPairDemandSite(t)
		s.start(t, 2, time.Minute)
		began := time.Now()
		s.cancel()
		if err := s.wait(t); !errors.Is(err, context.Canceled) {
			t.Fatal("expected a cancellation", err)
		}
		if elapsed := time.Since(began); elapsed > 5*time.Second {
			t.Fatal("the owner kept waiting", elapsed)
		}
		s.booted(t, 0)
	})
	t.Run("canceled_during_visit", func(t *testing.T) {
		s := newPairDemandSite(t)
		booting := make(chan struct{})
		s.boot = func(ctx context.Context) error {
			close(booting)
			<-ctx.Done()
			return ctx.Err()
		}
		s.start(t, 2, time.Minute)
		answers := ask(s.urls, 1)
		<-booting
		s.cancel()
		// The owner sends no reply, and it releases the client.
		if got := <-answers; got.reply != "" {
			t.Fatal("answered a canceled visit", len(got.reply))
		}
		if err := s.wait(t); !errors.Is(err, context.Canceled) {
			t.Fatal("expected a cancellation", err)
		}
		s.booted(t, 1)
	})
	// A verified guest is not enough. The client must be able to take the reply.
	t.Run("lost_client", func(t *testing.T) {
		s := newPairDemandSite(t)
		client := make(chan *net.TCPConn, 1)
		s.boot = func(context.Context) error {
			// Reset the connection, so that no reply can be sent.
			conn := <-client
			err := errors.Join(conn.SetLinger(0), conn.Close())
			// Let the reset arrive. A real boot takes much longer.
			time.Sleep(200 * time.Millisecond)
			return err
		}
		s.start(t, 2, time.Minute)
		conn, err := net.DialTimeout("tcp4", s.urls[1].host, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := io.WriteString(conn, s.urls[1].request()); err != nil {
			t.Fatal(err)
		}
		client <- conn.(*net.TCPConn)
		if err := s.wait(t); err == nil {
			t.Fatal("confirmed a visit without a reply")
		}
		s.booted(t, 1)
	})
}

// Without a whole publication nobody may get a visit.
func TestPairDemandPublication(t *testing.T) {
	silent := writerFunc(func(p []byte) (int, error) {
		t.Error("published URLs after a refusal")
		return len(p), nil
	})
	for _, tc := range []struct {
		name  string
		out   io.Writer
		setup func(*pairDemandSite)
		want  error
	}{
		{"short", writerFunc(func(p []byte) (int, error) { return len(p) - 1, nil }), nil, errPairPublish},
		{"failed", writerFunc(func([]byte) (int, error) { return 0, io.ErrClosedPipe }), nil, io.ErrClosedPipe},
		{"changed", silent, func(s *pairDemandSite) { s.changed.Store(true) }, composeplan.ErrIdentity},
		{"closed_port", silent, func(s *pairDemandSite) { s.ports[1].Close(context.Background()) }, net.ErrClosed},
		{"stale_route", silent, func(s *pairDemandSite) { s.routes[1].Generation = 0 }, forward.ErrRoute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newPairDemandSite(t)
			s.out = tc.out
			if tc.setup != nil {
				tc.setup(s)
			}
			if err := s.demand(t.Context(), 1, s.read); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			s.booted(t, 0)
		})
	}
}

// newPairDemand is a session on a finished pair without a real guest.
func newPairDemand(t *testing.T, bundle, kernel string, idle bool, visits int) *pairReopening {
	t.Helper()
	r := newPairReopening(t, bundle, kernel, idle)
	r.turns = visits
	return r
}

// checkBoots requires this many guests so far and no copy of the disk.
func (r *pairReopening) checkBoots(t *testing.T, boots int) {
	t.Helper()
	got := pairBoots(t, r.temp)
	if len(got) != boots {
		t.Fatal("wrong number of guests", len(got), boots, r.fault())
	}
	for _, phase := range got {
		if phase != r.phase {
			t.Fatal("wrong kind of guest", phase)
		}
	}
	if left, err := filepath.Glob(filepath.Join(r.temp, "sf-reopen-*")); err != nil || len(left) != 0 {
		t.Fatal("a copy of the disk exists without a guest", len(left), err)
	}
}

// Every visit boots its own guest with a new copy, and none exists in between.
func TestPairDemand(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	for _, tc := range []struct {
		name  string
		order []int
	}{
		{"plain", []int{1, 1, 0}},
		{"idle", []int{1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPairDemand(t, bundle, kernel, tc.name == "idle", len(tc.order))
			before := r.evidence(t)
			// The host may sleep between two visits, but not during one.
			var sleeps atomic.Int32
			r.power = func() (powerState, error) {
				return powerState{"sleep", fmt.Sprint(sleeps.Load())}, nil
			}
			r.start(t)
			urls := r.published(t)
			for boots, i := range tc.order {
				refuseCrossed(t, urls)
				r.checkBoots(t, boots)
				// The waiting owner excludes every other reader.
				if _, err := openPairSource(t.Context(), r.prepared); !errors.Is(err, syscall.EWOULDBLOCK) {
					t.Fatal("expected a locked source", err)
				}
				urls[i].expect(t, urls[i].request(), pairVerifiedReply)
				r.checkBoots(t, boots+1)
				sleeps.Add(1)
			}
			if err := r.wait(t); err != nil {
				t.Fatal(err, r.fault())
			}
			r.checkBoots(t, len(tc.order))
			r.unchanged(t, before)
			// The next owner can use the same pair in the earlier form.
			r.turns = 0
			r.verified(t)
			r.unchanged(t, before)
		})
	}
}

// No refusal may reach a launcher, copy the disk or publish a URL.
func TestPairDemandRefusals(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	r := newPairDemand(t, bundle, kernel, false, 2)
	for _, visits := range []int{-1, 5} {
		bad := *r
		bad.turns = visits
		if err := bad.refuse(t, "number"); err != errPairVisits {
			t.Fatal("expected a wrong number", visits, err)
		}
	}
	if err := ServePairDemand(t.Context(), r.inputs, bundle, kernel, 0, nil); err != errPairVisits {
		t.Fatal("expected a wrong number", err)
	}
	swapped := *r
	swapped.inputs[0], swapped.inputs[1] = r.inputs[1], r.inputs[0]
	swapped.refuse(t, "swapped")
	unused := *r
	unused.inputs = newPairInputs(t)
	unused.refuse(t, "unused")

	reset := r.keep(t, false)
	for _, name := range pairJournal(false) {
		path := filepath.Join(r.journal, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		writeTrialFile(t, path, damagePairFile(t, name, data))
		r.refuse(t, "changed "+name)
		reset(t)
	}
	store, err := recovery.OpenCommitted(r.journal)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.refuse(t, "held lock"); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal("expected a locked journal", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for i := range r.inputs {
		held, err := net.Listen("tcp4", pairHost(r.prepared.port(i)))
		if err != nil {
			t.Fatal(err)
		}
		busy := *r
		busy.reserve = reservePairPort
		busy.refuse(t, "busy port")
		if err := held.Close(); err != nil {
			t.Fatal(err)
		}
	}
	r.checkBoots(t, 0)
}

// The reply waits for both values and for the clean end of the guest, so each of
// these failures also reaches a client that asked for the other project.
func TestPairDemandGuestFailures(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	r := newPairDemand(t, bundle, kernel, true, 2)
	fail := func(t *testing.T, i int, want error) {
		t.Helper()
		before, boots := r.evidence(t), len(pairBoots(t, r.temp))
		r.start(t)
		urls := r.published(t)
		urls[i].expect(t, urls[i].request(), demandFailed)
		if err := r.wait(t); err == nil || want != nil && !errors.Is(err, want) {
			t.Fatal("expected a failed session", err, r.fault())
		}
		r.checkBoots(t, boots+1)
		r.unchanged(t, before)
	}
	for _, tc := range []struct {
		name, fault string
		want        error // any failure if nil
	}{
		{"one_job", fakePairOneJob, errPairJobs},
		{"crossed_value", fakePairCrossed, errPairReply},
		{"stale_challenge", fakePairStale, errPairReply},
		{"lost_job", fakePairLostJob, errPairJobs},
		{"lost_reply", fakePairLostReply, nil},
		{"unclean_end", fakePairUnclean, nil},
		{"unwritten_copy", fakePairUnwritten, recovery.ErrInvalid},
		{"replaced_copy", fakePairReplaced, recovery.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPairFault(t, kernel, tc.fault+"@pair-reopen-idle")
			fail(t, 1, tc.want)
		})
	}
	setPairFault(t, kernel, "")
	// The first value is right. Only the visit's second check can see this.
	t.Run("other_value", func(t *testing.T) {
		path := filepath.Join(r.journal, pairIdleReceiptFile)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		writeTrialFile(t, path, wrongSecondValue(t, data))
		fail(t, 0, nil)
		writeTrialFile(t, path, data)
	})
	before := r.evidence(t)
	r.start(t)
	for _, url := range r.published(t) {
		url.expect(t, url.request(), pairVerifiedReply)
	}
	if err := r.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	r.unchanged(t, before)
}

// Everything on the host can also end a session, with or without a guest.
func TestPairDemandInterrupted(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	t.Run("canceled_boot", func(t *testing.T) {
		setPairFault(t, kernel, fakePairHang+"@pair-reopen-plain")
		r := newPairDemand(t, bundle, kernel, false, 2)
		before := r.evidence(t)
		r.start(t)
		answers := ask(r.published(t), 1)
		limit := time.After(30 * time.Second)
		for len(pairBoots(t, r.temp)) == 0 {
			select {
			case <-r.done:
				t.Fatal("the session ended before the boot", r.err, r.fault())
			case <-limit:
				t.Fatal("the guest did not start")
			case <-time.After(5 * time.Millisecond):
			}
		}
		began := time.Now()
		r.cancel()
		if got := <-answers; got.reply != "" {
			t.Fatal("answered a canceled visit", len(got.reply))
		}
		if err := r.wait(t); err == nil {
			t.Fatal("expected a canceled session")
		}
		if elapsed := time.Since(began); elapsed > 5*time.Second {
			t.Fatal("the launcher outlived the cancellation", elapsed)
		}
		r.checkBoots(t, 1)
		r.unchanged(t, before)
	})
	setPairFault(t, kernel, "")
	t.Run("canceled_while_idle", func(t *testing.T) {
		r := newPairDemand(t, bundle, kernel, true, 2)
		before := r.evidence(t)
		r.start(t)
		r.published(t)
		r.cancel()
		if err := r.wait(t); !errors.Is(err, context.Canceled) {
			t.Fatal("expected a cancellation", err)
		}
		r.checkBoots(t, 0)
		r.unchanged(t, before)
	})
	t.Run("deadline", func(t *testing.T) {
		r := newPairDemand(t, bundle, kernel, false, 1)
		r.limit = 3 * time.Second
		before := r.evidence(t)
		r.start(t)
		r.published(t)
		if err := r.wait(t); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("expected the end of the session", err)
		}
		r.checkBoots(t, 0)
		r.unchanged(t, before)
	})
	t.Run("suspended", func(t *testing.T) {
		r := newPairDemand(t, bundle, kernel, false, 1)
		// A sample that differs from the first one means that the host slept.
		var samples atomic.Int32
		r.power = func() (powerState, error) {
			if samples.Add(1) > 1 {
				return powerState{"later sleep", "later wake"}, nil
			}
			return steadyPower()
		}
		before := r.evidence(t)
		r.start(t)
		urls := r.published(t)
		if samples.Load() != 0 {
			t.Fatal("an idle session prepared a launch")
		}
		urls[0].expect(t, urls[0].request(), demandFailed)
		if err := r.wait(t); err == nil {
			t.Fatal("expected an interrupted visit")
		}
		r.unchanged(t, before)
	})
	// Nobody uses the lost port here, and no guest runs. The owner must still end.
	t.Run("lost_port", func(t *testing.T) {
		for i := range 2 {
			r := newPairDemand(t, bundle, kernel, false, 2)
			reserve, lost := r.reserve, make(chan struct{})
			r.reserve = func(service forward.Service, port int) (pairPort, error) {
				p, err := reserve(service, port)
				if err != nil || service != r.prepared.service(i) {
					return p, err
				}
				return pairLostPort{p, lost}, nil
			}
			before := r.evidence(t)
			lose := sync.OnceFunc(func() { close(lost) })
			defer lose() // the session waits for this listener
			r.start(t)
			r.published(t)
			lose()
			if err := r.wait(t); !errors.Is(err, net.ErrClosed) {
				t.Fatal("expected a lost port", i, err)
			}
			r.checkBoots(t, 0)
			r.unchanged(t, before)
		}
	})

	// The first visit was right. The next one must not copy the changed pair.
	for name, change := range map[string]func(r *pairReopening, aside string) error{
		"replaced_disk": func(r *pairReopening, aside string) error {
			return swapFile(filepath.Join(r.journal, pairDiskFile), aside)
		},
		"changed_checkout": func(r *pairReopening, _ string) error {
			return os.WriteFile(filepath.Join(r.inputs[0].Root, "compose.yaml"), []byte("services: {}\n"), 0600)
		},
		"pending_update": func(r *pairReopening, _ string) error {
			return os.WriteFile(filepath.Join(r.journal, "pending"), nil, 0600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPairDemand(t, bundle, kernel, false, 3)
			r.start(t)
			urls := r.published(t)
			urls[1].expect(t, urls[1].request(), pairVerifiedReply)
			if err := change(r, filepath.Join(physicalTemp(t), "aside")); err != nil {
				t.Fatal(err)
			}
			after := r.evidence(t)
			urls[1].expect(t, urls[1].request(), demandFailed)
			if err := r.wait(t); err == nil {
				t.Fatal("verified a changed pair")
			}
			r.checkBoots(t, 1)
			r.unchanged(t, after)
		})
	}
}
