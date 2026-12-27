//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

// closeTap records how one handler ends its connection. Only that handler
// uses it until the trial reports the end of serve.
type closeTap struct {
	net.Conn
	write   func(net.Conn, []byte) (int, error) // replaces the write of the reply
	atWait  func()                              // runs just before the read that waits
	refuse  bool                                // fail to set the read deadline
	patient bool                                // wait for a client that is sure to close
	replied bool
	limit   time.Time // last deadline of the whole connection
	asked   time.Time
	until   time.Time // zero if the handler never started to wait
	reads   []int     // buffer sizes after the reply
	end     error

	whole bool   // the first read returns all of sent, however TCP splits it
	sent  []byte // the only write of the client, set before the handler runs
	first []byte // what that first read returned
}

func (c *closeTap) SetDeadline(t time.Time) error {
	c.limit = t
	return c.Conn.SetDeadline(t)
}

func (c *closeTap) SetReadDeadline(t time.Time) error {
	c.asked, c.until = time.Now(), t
	if c.refuse {
		return errors.New("no read deadline")
	}
	if c.patient {
		// A busy test host must not turn a prompt close into a timeout.
		// The requested deadline is checked on its own.
		t = c.asked.Add(10 * time.Second)
	}
	return c.Conn.SetReadDeadline(t)
}

func (c *closeTap) Write(p []byte) (int, error) {
	c.replied = true
	if c.write != nil {
		return c.write(c.Conn, p)
	}
	return c.Conn.Write(p)
}

func (c *closeTap) Read(p []byte) (int, error) {
	if !c.replied {
		if !c.whole || c.first != nil {
			return c.Conn.Read(p)
		}
		// The deadline that the handler set still ends this read.
		n, err := io.ReadAtLeast(c.Conn, p, len(c.sent))
		c.first = bytes.Clone(p[:n])
		return n, err
	}
	if c.atWait != nil {
		c.atWait()
	}
	c.reads = append(c.reads, len(p))
	n, err := c.Conn.Read(p)
	c.end = err
	return n, err
}

func (c *closeTap) checkWaited(t *testing.T, end error) {
	t.Helper()
	if !slices.Equal(c.reads, []int{1}) || !errors.Is(c.end, end) {
		t.Fatalf("got reads %v ending in %v, want one byte and %v", c.reads, c.end, end)
	}
	if c.until.After(c.asked.Add(20*time.Millisecond)) || c.until.After(c.limit) {
		t.Fatal("the wait can pass its limit", c.until.Sub(c.asked), c.limit.Sub(c.asked))
	}
}

func (c *closeTap) checkNoWait(t *testing.T) {
	t.Helper()
	if !c.until.IsZero() || len(c.reads) != 0 {
		t.Fatal("the handler waited for the client", c.until, c.reads)
	}
}

func TestCheckpointCloseOwner(t *testing.T) {
	port := reserve(t, forward.Service{Project: [32]byte{1}, Slot: 1})
	for _, phase := range []string{"", probe.CycleCreate, probe.CycleRead, probe.CycleWarm, probe.CycleAgain, probe.CycleContinue} {
		o := probeOwner{port: port}
		if phase != "" {
			o.disk = &cycleDisk{phase: phase}
		}
		// A resumed read also has the continue phase, but no plan.
		if o.requests().peerClose {
			t.Error("waits without a planned checkpoint", phase)
		}
		o.checkpoint = &trialCheckpoint{generation: 4}
		if !o.requests().peerClose {
			t.Error("does not wait with a planned checkpoint", phase)
		}
	}
}

func TestCheckpointCloseWait(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit time.Duration // time left on the connection
		took  time.Duration
		end   error
	}{
		{"closed", time.Second, 7 * time.Millisecond, io.EOF},
		{"open", time.Second, 20 * time.Millisecond, os.ErrDeadlineExceeded},
		{"connection deadline", 5 * time.Millisecond, 5 * time.Millisecond, os.ErrDeadlineExceeded},
		{"expired connection", -time.Millisecond, 0, os.ErrDeadlineExceeded},
		{"data", time.Second, 0, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				own, peer := net.Pipe()
				defer peer.Close()
				defer own.Close()
				start := time.Now()
				tap := &closeTap{Conn: own, replied: true, limit: start.Add(tc.limit)}
				sent := make(chan int, 1)
				switch tc.name {
				case "closed":
					time.AfterFunc(tc.took, func() { peer.Close() })
				case "data":
					go func() {
						n, _ := peer.Write([]byte("GET / HTTP/1.1\r\n\r\n"))
						sent <- n
					}()
				}
				awaitPeerClose(t.Context(), tap, tap.limit)
				if took := time.Since(start); took != tc.took {
					t.Fatalf("waited %s, want %s", took, tc.took)
				}
				tap.checkWaited(t, tc.end)
				if tc.name == "data" {
					own.Close()
					if n := <-sent; n != 1 {
						t.Fatal("read more than one byte", n)
					}
				}
			})
		})
	}
	t.Run("canceled", func(t *testing.T) {
		own, peer := net.Pipe()
		defer peer.Close()
		defer own.Close()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		tap := &closeTap{Conn: own, replied: true}
		awaitPeerClose(ctx, tap, time.Now().Add(time.Second))
		tap.checkNoWait(t)
	})
	t.Run("no deadline", func(t *testing.T) {
		own, peer := net.Pipe()
		defer peer.Close()
		defer own.Close()
		tap := &closeTap{Conn: own, replied: true, refuse: true}
		awaitPeerClose(t.Context(), tap, time.Now().Add(time.Second))
		if len(tap.reads) != 0 {
			t.Fatal("read without a deadline")
		}
	})
}

// closeTrial runs the real port, gate, relay and handler. The guest end of the
// relay stays in this process and a sleeping child takes the launcher's place.
type closeTrial struct {
	ctx    context.Context
	port   *forward.Port
	gate   *wake.Gate
	start  recovery.Record
	reads  *probeReads
	guest  *relay.Link
	taps   chan *closeTap // one for each connection, in order
	served chan struct{}
}

func closeCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const closePrevious = "0123456789abcdef0123456789abcdef"

// A renewed trial starts asleep at generation 3 and wakes on its first GET.
func newCloseTrial(t *testing.T, planned, renewed bool) *closeTrial {
	t.Helper()
	dir := t.TempDir()
	closeCheck(t, os.Chmod(dir, 0700))
	store, err := recovery.Open(dir)
	closeCheck(t, err)
	t.Cleanup(func() { store.Close() })
	saved, err := store.Create(recovery.Key{Project: [32]byte{1}, Volume: 1})
	closeCheck(t, err)
	service := forward.Service{Project: saved.Project, Slot: 1}
	port := reserve(t, service)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	f := &closeTrial{ctx: ctx, port: port, taps: make(chan *closeTap, 1), served: make(chan struct{}, 1)}
	t.Cleanup(func() {
		defer cancel()
		if f.gate != nil {
			_ = f.gate.Stop() // it can already be asleep or retired
		}
		if err := port.Close(ctx); err != nil {
			t.Error("the port did not drain:", err)
		}
	})
	owner := probeOwner{port: port, disk: &cycleDisk{phase: probe.CycleCreate}, current: func() error { return nil }}
	if planned {
		owner.checkpoint = &trialCheckpoint{generation: 5}
	}
	if renewed {
		owner.disk.phase = probe.CycleContinue
		owner.readPath = newTrialToken()
	}
	f.reads = owner.requests()
	serve := func(ctx context.Context, g *wake.Gate, route forward.Route, c net.Conn) {
		tap := <-f.taps
		tap.Conn = c
		f.reads.serve(ctx, g, route, tap)
		f.served <- struct{}{}
	}
	if !renewed {
		f.gate, f.start, err = wake.PrepareStart(store, saved, port, 12*time.Second, serve)
		closeCheck(t, err)
		f.launch(t)
		closeCheck(t, f.reads.publish(io.Discard))
		return f
	}
	for saved.Generation < 3 {
		saved, err = store.Update(saved, recovery.Starting)
		closeCheck(t, err)
		saved, err = store.Update(saved, recovery.Sleeping)
		closeCheck(t, err)
	}
	f.reads.generation = 4
	f.reads.demand = make(chan recovery.Record, 1)
	f.reads.previous = closePrevious
	closeCheck(t, f.reads.publish(io.Discard))
	g, err := wake.Open(store, saved.Key, 12*time.Second)
	closeCheck(t, err)
	f.gate = g
	closeCheck(t, g.Arm(saved, port, forward.Route{Service: service, Generation: 4}, func(ctx context.Context, r forward.Route, c net.Conn) {
		serve(ctx, g, r, c)
	}))
	return f
}

func (f *closeTrial) launch(t *testing.T) {
	t.Helper()
	series := f.reads.warm
	route := relay.Route{Project: f.start.Project, Generation: f.start.Generation, Service: 1}
	wire, peer := net.Pipe()
	var host session.Host
	boot, err := host.Begin(wire, route)
	closeCheck(t, err)
	key, relayKey := control.NewKey(), relay.NewKey()
	open := relay.Open
	if series {
		open = relay.OpenSeries
	}
	f.guest, err = open(peer, relay.Guest, route, relayKey)
	closeCheck(t, err)
	ctx, stop := context.WithCancel(f.ctx)
	t.Cleanup(func() {
		stop()
		f.guest.Close()
		if err := boot.Retire(f.ctx); err != nil {
			t.Error("the boot did not retire:", err)
		}
	})
	cmd := exec.Command("/bin/sleep", "60")
	cmd.Dir = "/"
	cmd.Env = []string{}
	process, err := f.gate.Launch(ctx, f.start, boot, cmd)
	closeCheck(t, err)
	t.Cleanup(func() {
		stop()
		_ = process.Wait() // the child was killed
	})
	go control.Serve(ctx, f.guest, key, func() control.Status {
		return control.Status{Running: 2, MemoryBytes: 1 << 20}
	})
	_, err = process.Connect(key, relayKey, series)
	closeCheck(t, err)
}

// answer serves one guest call and reports the body before it sends it.
func (f *closeTrial) answer(slot byte, suffix string) <-chan string {
	body := make(chan string, 1)
	go f.guest.Respond(f.ctx, slot, func(_ context.Context, payload []byte) ([]byte, error) {
		reply := "api:" + string(payload) + suffix
		body <- reply
		return []byte(reply), nil
	})
	return body
}

func (f *closeTrial) send(t *testing.T, tap *closeTap, method, path, rest string) net.Conn {
	t.Helper()
	tap.sent = fmt.Appendf(nil, "%s /%s HTTP/1.1\r\nHost: %s\r\n%s", method, path, f.port.Address(), rest)
	f.taps <- tap
	c, err := net.Dial("tcp4", f.port.Address())
	closeCheck(t, err)
	t.Cleanup(func() { c.Close() })
	closeCheck(t, c.SetDeadline(time.Now().Add(10*time.Second)))
	_, err = c.Write(tap.sent)
	closeCheck(t, err)
	return c
}

func closeReceive[T any](t *testing.T, f *closeTrial, from <-chan T) (v T) {
	t.Helper()
	select {
	case v = <-from:
	case <-f.ctx.Done():
		t.Fatal(f.ctx.Err())
	}
	return v
}

func closeReply(header, body string) string {
	return fmt.Sprintf("HTTP/1.1 200 OK\r\n%sCache-Control: no-store\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", header, len(body), body)
}

// finish reads exactly the reply, like a client that trusts Content-Length,
// and closes before the server does.
func (f *closeTrial) finish(t *testing.T, c net.Conn, want string) {
	t.Helper()
	got := make([]byte, len(want))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != want {
		t.Fatalf("got reply %q, want %q: %v", got, want, err)
	}
	closeCheck(t, c.Close())
	closeReceive(t, f, f.served)
}

// reclaim closes the service port and reserves it again.
func (f *closeTrial) reclaim(t *testing.T) {
	t.Helper()
	addr, err := net.ResolveTCPAddr("tcp4", f.port.Address())
	closeCheck(t, err)
	closeCheck(t, f.port.Close(f.ctx))
	// TIME_WAIT on the service port lasts far longer than this limit.
	wait, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	again, err := forward.Reclaim(wait, f.port.Service(), addr.Port, func() error { return nil })
	if err != nil {
		t.Fatal("the port stayed busy after the clients closed first:", err)
	}
	closeCheck(t, again.Close(f.ctx))
}

// read sends one GET to a renewed trial and checks the whole exchange. The
// caller must have the turn on offer.
func (f *closeTrial) read(t *testing.T, turn string) *closeTap {
	t.Helper()
	tap := &closeTap{patient: true}
	ask := "Stackfork-Read: " + turn + "\r\n"
	header := ask
	cold := turn == "next-4"
	if cold {
		ask += "Prefer: " + continuationPreference + "\r\n"
		header += "Preference-Applied: " + continuationPreference + "\r\n"
	}
	c := f.send(t, tap, "GET", f.reads.readPath, ask+"\r\n")
	if cold {
		// The cold GET is the demand that boots the guest.
		f.start = closeReceive(t, f, f.reads.demand)
		f.launch(t)
	}
	body := closeReceive(t, f, f.answer(2, ":"+closePrevious))
	f.finish(t, c, closeReply(header, body))
	closeCheck(t, <-f.reads.results)
	return tap
}

func TestCheckpointCloseFirstBoot(t *testing.T) {
	f := newCloseTrial(t, true, false)
	for i, method := range []string{"PUT", "GET"} {
		published, idle := 0, i == 0
		var idleErr error
		tap := &closeTap{patient: true}
		tap.atWait = func() {
			published = len(f.reads.results)
			if i == 1 {
				// The gate refuses sleep while a dispatch is active.
				idle, idleErr = f.gate.SleepIfIdle(time.Nanosecond)
			}
		}
		body := f.answer(byte(i+1), "")
		c := f.send(t, tap, method, f.reads.tokens[i], "\r\n")
		f.finish(t, c, closeReply("", closeReceive(t, f, body)))
		tap.checkWaited(t, io.EOF)
		if published != 1 {
			t.Fatal("waited before the result was out", method)
		}
		if !idle || idleErr != nil {
			t.Fatal("waited inside the dispatch", idleErr)
		}
		closeCheck(t, <-f.reads.results)
	}
	f.reclaim(t)
}

func TestCheckpointCloseRenewed(t *testing.T) {
	for _, planned := range []bool{true, false} {
		t.Run(fmt.Sprintf("planned=%t", planned), func(t *testing.T) {
			f := newCloseTrial(t, planned, true)
			for i, turn := range []string{"next-4", "warm-4-1"} {
				if i > 0 {
					f.reads.offer.Store(&readOffer{label: turn, until: time.Now().Add(10 * time.Second)})
				}
				tap := f.read(t, turn)
				if planned {
					tap.checkWaited(t, io.EOF)
				} else {
					tap.checkNoWait(t)
				}
			}
		})
	}
}

// A client that reads until EOF still gets its whole reply and then the close.
func TestCheckpointCloseEOFClient(t *testing.T) {
	f := newCloseTrial(t, true, false)
	tap := &closeTap{}
	body := f.answer(1, "")
	c := f.send(t, tap, "PUT", f.reads.tokens[0], "\r\n")
	got, err := io.ReadAll(c)
	if want := closeReply("", closeReceive(t, f, body)); err != nil || string(got) != want {
		t.Fatalf("got reply %q, want %q: %v", got, want, err)
	}
	closeReceive(t, f, f.served)
	closeCheck(t, <-f.reads.results)
	tap.checkWaited(t, os.ErrDeadlineExceeded)
}

func TestCheckpointCloseNoWait(t *testing.T) {
	broken := errors.New("broken reply")
	for _, tc := range []struct {
		name         string
		unplanned    bool
		whole        bool
		method, rest string
		suffix       string // makes the guest reply wrong
		write        func(*closeTrial, net.Conn, []byte) (int, error)
		refused      bool // before any dispatch
		result       error
		cut          int // bytes missing from the reply, -1 for all of it
	}{
		{name: "no plan", unplanned: true},
		{name: "more input", whole: true, rest: "\r\nGET / HTTP/1.1\r\n\r\n"},
		{name: "request body", whole: true, rest: "Content-Length: 1\r\n\r\nx", refused: true},
		{name: "wrong method", method: "GET", refused: true},
		{name: "wrong guest reply", suffix: "x", result: relay.ErrProtocol, cut: -1},
		{name: "short write", cut: 1, write: func(_ *closeTrial, c net.Conn, p []byte) (int, error) {
			return c.Write(p[:len(p)-1])
		}},
		{name: "failed write", cut: -1, result: broken, write: func(*closeTrial, net.Conn, []byte) (int, error) {
			return 0, broken
		}},
		{name: "retired", result: context.Canceled, write: func(f *closeTrial, c net.Conn, p []byte) (int, error) {
			n, err := c.Write(p)
			// Retire cancels the handler even if its own wait is over.
			expired, cancel := context.WithCancel(f.ctx)
			cancel()
			_ = f.port.Retire(expired, forward.Route{Service: f.port.Service(), Generation: f.start.Generation})
			return n, err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCloseTrial(t, !tc.unplanned, false)
			tap := &closeTap{whole: tc.whole}
			if tc.write != nil {
				tap.write = func(c net.Conn, p []byte) (int, error) { return tc.write(f, c, p) }
			}
			method, rest := tc.method, tc.rest
			if method == "" {
				method = "PUT"
			}
			if rest == "" {
				rest = "\r\n"
			}
			var body <-chan string
			if !tc.refused {
				body = f.answer(1, tc.suffix)
			}
			c := f.send(t, tap, method, f.reads.tokens[0], rest)
			got, err := io.ReadAll(c)
			closeCheck(t, err)
			closeReceive(t, f, f.served)
			if tc.whole && !bytes.Equal(tap.first, tap.sent) {
				t.Fatalf("the first read got %q, want %q", tap.first, tap.sent)
			}
			tap.checkNoWait(t)
			if tc.refused {
				if !bytes.HasPrefix(got, []byte("HTTP/1.1 404 ")) || len(f.reads.results) != 0 {
					t.Fatalf("got reply %q and %d results, want a refusal", got, len(f.reads.results))
				}
				return
			}
			want := closeReply("", closeReceive(t, f, body))
			if tc.cut < 0 {
				want = ""
			} else {
				want = want[:len(want)-tc.cut]
			}
			if string(got) != want {
				t.Fatalf("got reply %q, want %q", got, want)
			}
			if err := <-f.reads.results; !errors.Is(err, tc.result) {
				t.Fatalf("got result %v, want %v", err, tc.result)
			}
		})
	}
}

func closeOffer(turn string) string {
	return "HTTP/1.1 204 No Content\r\nStackfork-Read: " + turn + "\r\nCache-Control: no-store\r\nConnection: close\r\n\r\n"
}

// checkUntouched reports a wake, a result or a cold turn that a request without
// a read must not cause.
func (f *closeTrial) checkUntouched(t *testing.T, claimed bool) {
	t.Helper()
	if len(f.reads.demand) != 0 || len(f.reads.results) != 0 || f.reads.used[0].Load() != claimed {
		t.Fatal("changed the trial", len(f.reads.demand), len(f.reads.results), f.reads.used[0].Load())
	}
}

// HEAD runs before and after each GET, so every GET proves that the HEAD
// before it left the turn free.
func TestCheckpointCloseHeadOffers(t *testing.T) {
	for _, planned := range []bool{true, false} {
		t.Run(fmt.Sprintf("planned=%t", planned), func(t *testing.T) {
			f := newCloseTrial(t, planned, true)
			head := func(turn string, claimed bool) {
				t.Helper()
				tap := &closeTap{patient: true}
				c := f.send(t, tap, "HEAD", f.reads.readPath, "\r\n")
				f.finish(t, c, closeOffer(turn))
				if planned {
					tap.checkWaited(t, io.EOF)
				} else {
					tap.checkNoWait(t)
				}
				f.checkUntouched(t, claimed)
			}
			head("next-4", false)
			f.read(t, "next-4")
			head("busy", true) // the owner has no new offer yet
			offer := &readOffer{label: "warm-4-1", until: time.Now().Add(30 * time.Second)}
			f.reads.offer.Store(offer)
			head("warm-4-1", true)
			if offer.used.Load() {
				t.Fatal("HEAD spent the offer")
			}
			f.read(t, "warm-4-1")
			head("busy", true) // the offer is spent
		})
	}
}

// A HEAD that stays open cannot delay the wake or the read of a GET.
func TestCheckpointCloseHeadOpen(t *testing.T) {
	f := newCloseTrial(t, true, true)
	waiting := make(chan struct{})
	tap := &closeTap{patient: true, atWait: func() { close(waiting) }}
	c := f.send(t, tap, "HEAD", f.reads.readPath, "\r\n")
	closeReceive(t, f, waiting)
	f.checkUntouched(t, false)
	f.read(t, "next-4")
	f.finish(t, c, closeOffer("next-4"))
	tap.checkWaited(t, io.EOF)
}

func TestCheckpointCloseHeadPort(t *testing.T) {
	f := newCloseTrial(t, true, true)
	for _, turn := range []string{"next-4", "busy"} {
		f.reads.used[0].Store(turn == "busy")
		tap := &closeTap{patient: true}
		f.finish(t, f.send(t, tap, "HEAD", f.reads.readPath, "\r\n"), closeOffer(turn))
		tap.checkWaited(t, io.EOF)
	}
	f.reclaim(t)
}

// Reading until EOF also shows that nothing follows the headers.
func TestCheckpointCloseHeadEOFClient(t *testing.T) {
	f := newCloseTrial(t, true, true)
	for _, turn := range []string{"next-4", "busy"} {
		f.reads.used[0].Store(turn == "busy")
		tap := &closeTap{}
		c := f.send(t, tap, "HEAD", f.reads.readPath, "\r\n")
		got, err := io.ReadAll(c)
		if want := closeOffer(turn); err != nil || string(got) != want {
			t.Fatalf("got reply %q, want %q: %v", got, want, err)
		}
		closeReceive(t, f, f.served)
		tap.checkWaited(t, os.ErrDeadlineExceeded)
		f.checkUntouched(t, turn == "busy")
	}
}

func TestCheckpointCloseHeadNoWait(t *testing.T) {
	refusal := func(status, header string) string {
		return "HTTP/1.1 " + status + "\r\n" + header + "Cache-Control: no-store\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"
	}
	offer := closeOffer("next-4")
	for _, tc := range []struct {
		name         string
		whole        bool
		claimed      bool
		method, path string // HEAD on the shared path if empty
		rest         string
		write        func(*closeTrial, net.Conn, []byte) (int, error)
		want         string
	}{
		{name: "more input", whole: true, rest: "\r\nGET / HTTP/1.1\r\n\r\n", want: offer},
		{name: "short write", want: offer[:len(offer)-1], write: func(_ *closeTrial, c net.Conn, p []byte) (int, error) {
			return c.Write(p[:len(p)-1])
		}},
		{name: "failed write", write: func(*closeTrial, net.Conn, []byte) (int, error) {
			return 0, errors.New("broken reply")
		}},
		{name: "late write error", want: offer, write: func(_ *closeTrial, c net.Conn, p []byte) (int, error) {
			n, _ := c.Write(p)
			return n, errors.New("broken reply")
		}},
		{name: "retired", want: offer, write: func(f *closeTrial, c net.Conn, p []byte) (int, error) {
			n, err := c.Write(p)
			// Retire cancels the handler even if its own wait is over.
			expired, cancel := context.WithCancel(f.ctx)
			cancel()
			_ = f.port.Retire(expired, forward.Route{Service: f.port.Service(), Generation: 4})
			return n, err
		}},
		{name: "request body", whole: true, rest: "Content-Length: 1\r\n\r\nx", want: refusal("404 Not Found", "")},
		{name: "unknown path", path: "other", want: refusal("404 Not Found", "")},
		{name: "stale GET", method: "GET", rest: "Stackfork-Read: first\r\n\r\n", want: refusal("409 Conflict", "")},
		{name: "busy GET", method: "GET", claimed: true,
			rest: "Stackfork-Read: next-4\r\nPrefer: " + continuationPreference + "\r\n\r\n",
			want: refusal("503 Service Unavailable", "Stackfork-Read: busy\r\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCloseTrial(t, true, true)
			f.reads.used[0].Store(tc.claimed)
			tap := &closeTap{whole: tc.whole}
			if tc.write != nil {
				tap.write = func(c net.Conn, p []byte) (int, error) { return tc.write(f, c, p) }
			}
			method, path, rest := tc.method, tc.path, tc.rest
			if method == "" {
				method = "HEAD"
			}
			if path == "" {
				path = f.reads.readPath
			}
			if rest == "" {
				rest = "\r\n"
			}
			c := f.send(t, tap, method, path, rest)
			got, err := io.ReadAll(c)
			if err != nil || string(got) != tc.want {
				t.Fatalf("got reply %q, want %q: %v", got, tc.want, err)
			}
			closeReceive(t, f, f.served)
			if tc.whole && !bytes.Equal(tap.first, tap.sent) {
				t.Fatalf("the first read got %q, want %q", tap.first, tap.sent)
			}
			tap.checkNoWait(t)
			f.checkUntouched(t, tc.claimed)
		})
	}
}
