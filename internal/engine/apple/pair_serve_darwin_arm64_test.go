//go:build enginevm

package apple

import (
	"context"
	"errors"
	"io"
	"net"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
)

var pairVerifiedReply = demandReply("200 OK", "saved value verified\n")

// pairSite is one published server on two real loopback ports. A counter
// takes the place of the guest.
type pairSite struct {
	pairServer
	urls    [2]*statusServer
	reads   [2]atomic.Int32
	changed atomic.Bool // the preparations no longer match
	fail    error       // of every read
	sink    demandSink
	cancel  context.CancelFunc
	result  chan error
}

func newPairSite(t *testing.T) *pairSite {
	t.Helper()
	s := &pairSite{sink: make(demandSink, 4), result: make(chan error, 1)}
	for i := range s.ports {
		service := forward.Service{Project: [32]byte{byte(i + 1)}, Slot: 1}
		port, err := reservePairPort(service, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := port.Close(context.Background()); err != nil {
				t.Error(err)
			}
		})
		s.ports[i], s.routes[i] = port, forward.Route{Service: service, Generation: 4}
	}
	s.out = s.sink
	s.current = func() error {
		if s.changed.Load() {
			return composeplan.ErrIdentity
		}
		return nil
	}
	return s
}

func (s *pairSite) read(_ context.Context, i int) error {
	s.reads[i].Add(1)
	return s.fail
}

// start serves in the background and splits the only publication.
func (s *pairSite) start(t *testing.T, limit time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	s.cancel = cancel
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.result <- s.serve(ctx, s.read)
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

// splitPairURLs requires exactly one line for each host, in this order, with
// two different paths. A failure must not print them.
func splitPairURLs(t *testing.T, lines string, hosts [2]string) (urls [2]*statusServer) {
	t.Helper()
	parts := strings.SplitAfter(lines, "\n")
	if len(parts) != 3 || parts[2] != "" {
		t.Fatal("expected two URL lines", len(parts))
	}
	for i, host := range hosts {
		target, ok := strings.CutPrefix(parts[i], "http://"+host)
		if !ok || !regexp.MustCompile(`^/[0-9a-f]{32}\n$`).MatchString(target) {
			t.Fatal("unexpected publication", i, len(parts[i]))
		}
		urls[i] = &statusServer{host: host, target: strings.TrimSuffix(target, "\n")}
	}
	if urls[0].target == urls[1].target {
		t.Fatal("one private path for both projects")
	}
	return urls
}

func (s *pairSite) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-s.result:
		if len(s.sink) != 0 {
			t.Fatal("published more than once")
		}
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the pair server did not return")
		return nil
	}
}

func (s *pairSite) counted(t *testing.T, first, second int32) {
	t.Helper()
	if a, b := s.reads[0].Load(), s.reads[1].Load(); a != first || b != second {
		t.Fatal("wrong number of guest reads", a, b)
	}
}

// refuseCrossed sends every mix of the two hosts, ports and paths. None of
// them may reach the guest, whatever the server waits for.
func refuseCrossed(t *testing.T, urls [2]*statusServer) {
	t.Helper()
	for i, own := range urls {
		peer := urls[1-i]
		for name, request := range map[string]string{
			"path of the peer":     "GET " + peer.target + " HTTP/1.1\r\nHost: " + own.host + "\r\n\r\n",
			"host of the peer":     "GET " + own.target + " HTTP/1.1\r\nHost: " + peer.host + "\r\n\r\n",
			"whole peer request":   peer.request(),
			"absolute peer target": "GET http://" + peer.host + peer.target + " HTTP/1.1\r\nHost: " + own.host + "\r\n\r\n",
		} {
			if got, err := exchange(own.host, request); err != nil || got != demandMissing {
				t.Error("accepted a crossed request", i, name, len(got), err)
			}
		}
	}
}

func TestPairServe(t *testing.T) {
	s := newPairSite(t)
	s.start(t, time.Minute)
	first, second := s.urls[0], s.urls[1]
	refuseCrossed(t, s.urls)
	// The guest answers in one order only. An early visit is not used up.
	for range 2 {
		second.expect(t, second.request(), demandBusy)
	}
	s.counted(t, 0, 0)
	first.expect(t, first.request(), pairVerifiedReply)
	s.counted(t, 1, 0)
	first.expect(t, first.request(), demandBusy)
	refuseCrossed(t, s.urls)
	s.counted(t, 1, 0)
	second.expect(t, second.request(), pairVerifiedReply)
	if err := s.wait(t); err != nil {
		t.Fatal(err)
	}
	// The ports stay open until the guest has ended, but admit nobody.
	first.expect(t, first.request(), demandBusy)
	second.expect(t, second.request(), demandBusy)
	s.counted(t, 1, 1)
}

// Nothing but the exact request may use a visit.
func TestPairServeRequests(t *testing.T) {
	s := newPairSite(t)
	s.start(t, time.Minute)
	for i, url := range s.urls {
		host := "Host: " + url.host + "\r\n"
		get := "GET " + url.target + " HTTP/1.1\r\n" + host
		for name, request := range map[string]string{
			"head":     "HEAD " + url.target + " HTTP/1.1\r\n" + host + "\r\n",
			"put":      "PUT " + url.target + " HTTP/1.1\r\n" + host + "Content-Length: 0\r\n\r\n",
			"root":     "GET / HTTP/1.1\r\n" + host + "\r\n",
			"query":    "GET " + url.target + "?a=1 HTTP/1.1\r\n" + host + "\r\n",
			"old":      "GET " + url.target + " HTTP/1.0\r\n" + host + "\r\n",
			"name":     "GET " + url.target + " HTTP/1.1\r\nHost: " + strings.Replace(url.host, "127.0.0.1", "localhost", 1) + "\r\n\r\n",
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
		if i == 0 {
			s.counted(t, 0, 0)
		} else {
			s.counted(t, 1, 0)
		}
		url.expect(t, url.request(), pairVerifiedReply)
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err)
	}
	s.counted(t, 1, 1)
}

// One request wins each visit, however many arrive together.
func TestPairServeReplay(t *testing.T) {
	s := newPairSite(t)
	s.start(t, time.Minute)
	for _, url := range s.urls {
		const callers = 8
		type answer struct {
			reply string
			err   error
		}
		start, answers := make(chan struct{}), make(chan answer, callers)
		for range callers {
			go func() {
				<-start
				reply, err := exchange(url.host, url.request())
				answers <- answer{reply, err}
			}()
		}
		close(start)
		won := 0
		for range callers {
			switch got := <-answers; {
			case got.err != nil:
				t.Error(got.err)
			case got.reply == pairVerifiedReply:
				won++
			case got.reply != demandBusy:
				t.Error("unexpected reply", len(got.reply))
			}
		}
		if won != 1 {
			t.Fatal("expected one winner", won)
		}
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err)
	}
	s.counted(t, 1, 1)
}

func TestPairServeFailures(t *testing.T) {
	errRead := errors.New("read")
	t.Run("failed_read", func(t *testing.T) {
		s := newPairSite(t)
		s.fail = errRead
		s.start(t, time.Minute)
		s.urls[0].expect(t, s.urls[0].request(), demandFailed)
		if err := s.wait(t); !errors.Is(err, errRead) {
			t.Fatal("expected the failed read", err)
		}
		// A failed exchange is never repeated and never opens the other URL.
		for _, url := range s.urls {
			url.expect(t, url.request(), demandBusy)
		}
		s.counted(t, 1, 0)
	})
	t.Run("changed_before_visit", func(t *testing.T) {
		s := newPairSite(t)
		s.start(t, time.Minute)
		s.urls[0].expect(t, s.urls[0].request(), pairVerifiedReply)
		s.changed.Store(true)
		s.urls[1].expect(t, s.urls[1].request(), demandFailed)
		if err := s.wait(t); !errors.Is(err, composeplan.ErrIdentity) {
			t.Fatal("expected a changed preparation", err)
		}
		s.counted(t, 1, 0)
	})
	t.Run("changed_during_visit", func(t *testing.T) {
		s := newPairSite(t)
		check, calls := s.current, 0
		// The third check follows the first read.
		s.current = func() error {
			if calls++; calls == 3 {
				return composeplan.ErrIdentity
			}
			return check()
		}
		s.start(t, time.Minute)
		s.urls[0].expect(t, s.urls[0].request(), demandFailed)
		if err := s.wait(t); !errors.Is(err, composeplan.ErrIdentity) {
			t.Fatal("expected a changed preparation", err)
		}
		s.counted(t, 1, 0)
	})
	t.Run("deadline", func(t *testing.T) {
		s := newPairSite(t)
		s.start(t, 3*time.Second)
		s.urls[0].expect(t, s.urls[0].request(), pairVerifiedReply)
		if err := s.wait(t); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("expected the end of the visits", err)
		}
		s.counted(t, 1, 0)
	})
	t.Run("canceled", func(t *testing.T) {
		s := newPairSite(t)
		s.start(t, time.Minute)
		s.cancel()
		if err := s.wait(t); !errors.Is(err, context.Canceled) {
			t.Fatal("expected a cancellation", err)
		}
		s.counted(t, 0, 0)
	})
}

// Without a whole publication nobody may get a visit.
func TestPairServePublication(t *testing.T) {
	silent := writerFunc(func(p []byte) (int, error) {
		t.Error("published URLs after a refusal")
		return len(p), nil
	})
	for _, tc := range []struct {
		name  string
		out   io.Writer
		setup func(*pairSite)
		want  error
	}{
		{"short", writerFunc(func(p []byte) (int, error) { return len(p) - 1, nil }), nil, errPairPublish},
		{"failed", writerFunc(func([]byte) (int, error) { return 0, io.ErrClosedPipe }), nil, io.ErrClosedPipe},
		{"changed", silent, func(s *pairSite) { s.changed.Store(true) }, composeplan.ErrIdentity},
		{"closed_port", silent, func(s *pairSite) { s.ports[1].Close(context.Background()) }, net.ErrClosed},
		{"stale_route", silent, func(s *pairSite) { s.routes[1].Generation = 0 }, forward.ErrRoute},
		{"crossed_routes", silent, func(s *pairSite) { s.routes[0], s.routes[1] = s.routes[1], s.routes[0] }, forward.ErrRoute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newPairSite(t)
			s.out = tc.out
			if tc.setup != nil {
				tc.setup(s)
			}
			if err := s.serve(t.Context(), s.read); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			s.counted(t, 0, 0)
		})
	}
}
