//go:build enginevm

package apple

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
)

// warm returns the owner that ServeStatus uses for a warm session, with the
// test's own directory for private copies.
func (r statusReader) warm(visits int, idle time.Duration) statusDemand {
	d := r.demand()
	d.visits, d.idle, d.life = visits, idle, statusWarmLife
	return d
}

// logged returns the lines that the fake guests of this reader wrote.
func (r statusReader) logged(name string) []string {
	data, _ := os.ReadFile(filepath.Join(r.temp, name))
	return strings.Fields(string(data))
}

// checkGuests requires exactly this many finished warm boots and no private
// copy. Every boot must have used its whole series, and no challenge may come
// back in any of them.
func (r statusReader) checkGuests(t *testing.T, boots int) {
	t.Helper()
	r.checkRemoved(t)
	pids, reads := r.logged(fakeWarm), r.logged(fakeReads)
	if len(pids) != boots || len(reads) != boots*buildstatus.SeriesLimit {
		t.Fatal("wrong number of boots or reads", len(pids), len(reads), boots, r.fault())
	}
	if slices.Contains(reads, r.entry) {
		t.Fatal("a read had no challenge of its own")
	}
	slices.Sort(reads)
	if len(slices.Compact(reads)) != boots*buildstatus.SeriesLimit {
		t.Fatal("reused a challenge")
	}
	for _, line := range pids {
		pid, err := strconv.Atoi(line)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Fatal("launcher still running", err)
		}
	}
}

// awaitRetired returns once no guest has a private copy. The owner must still
// serve then. It sends nothing, because a request could start a boot.
func awaitRetired(t *testing.T, s *statusServer, copies func() []string) {
	t.Helper()
	limit := time.After(20 * time.Second)
	for len(copies()) != 0 {
		select {
		case <-s.done:
			t.Fatal("the owner ended with its idle guest", s.err)
		case <-limit:
			t.Fatal("the idle guest did not end")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (r statusReader) copies() []string {
	found, _ := filepath.Glob(filepath.Join(r.temp, "sf-read-*"))
	return found
}

func (s *statusServer) head() string {
	return "HEAD " + s.target + " HTTP/1.1\r\nHost: " + s.host + "\r\n\r\n"
}

// holdEnding stops the owner once, while it ends a guest that had one visit.
// It closes ending then and goes on after the test closes release.
func (r *statusReader) holdEnding(t *testing.T) (ending, release chan struct{}) {
	ending, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.power = func() (powerState, error) {
		// Only one visit was made, so the second read is a spare one.
		if len(r.logged(fakeReads)) > 1 {
			once.Do(func() {
				close(ending)
				select {
				case <-release:
				case <-t.Context().Done():
				}
			})
		}
		return steadyPower()
	}
	return ending, release
}

// startOffer runs the warm owner without a port. The test can therefore see
// its offer and bring its own connections. The result has no URL.
func startOffer(t *testing.T, r statusReader, visits int, idle time.Duration) (*statusServer, *statusOffer) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), statusDemandLimit)
	source, err := openStatusSource(ctx, r.root, r.base, r.bundle, r.kernel, r.entry)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	s, o := &statusServer{cancel: cancel, done: make(chan struct{})}, newStatusCloseOffer()
	burst := &statusBurst{offer: o, left: visits, idle: idle, life: statusWarmLife}
	go func() {
		defer close(s.done)
		s.err = errors.Join(burst.run(ctx, source, r.temp, r.power), source.close())
	}()
	t.Cleanup(func() {
		cancel()
		<-s.done
	})
	return s, o
}

// askOffer sends the exact request on a new connection. The client reads to
// the end and never closes first. If atWait is set, it runs in the owner after
// the whole reply, while the owner waits for the client to close.
func askOffer(ctx context.Context, o *statusOffer, atWait func()) <-chan string {
	own, peer := net.Pipe()
	conn := &statusCloseConn{closeTap{Conn: own, atWait: atWait}}
	go func() {
		defer own.Close()
		o.serve(ctx, forward.Route{}, conn)
	}()
	reply := make(chan string, 1)
	go func() {
		defer peer.Close()
		_, _ = io.WriteString(peer, statusCloseRequest)
		got, _ := io.ReadAll(peer)
		reply <- string(got)
	}()
	return reply
}

func expectReply(t *testing.T, reply <-chan string, want string) {
	t.Helper()
	select {
	case got := <-reply:
		if got != want {
			t.Fatalf("got reply %q, want %q", got, want)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the request got no reply")
	}
}

func TestStatusWarmLimits(t *testing.T) {
	d := newStatusDemand(3, false, true)
	if d.idle != time.Second || d.life != 10*time.Second || d.visits != 3 || d.limit != time.Minute || d.wait != 0 {
		t.Error("wrong limits for a warm session", d.idle, d.life, d.visits, d.limit, d.wait)
	}
	if d := newStatusDemand(3, true, true); d.wait != 35*time.Second || d.idle != time.Second {
		t.Error("a warm session cannot wait for its port", d.wait, d.idle)
	}
}

// Only a burst may use the series, because one read would leave it open. A
// burst cannot use another phase, and never the one that writes.
func TestStatusWarmRoute(t *testing.T) {
	for phase, want := range map[string]uint64{"status:create": 0, "status:resume": 0, "status:restore": 3} {
		s := openStatusSession(t, phase, statusClaims[0].record)
		route, err := statusLaunch{session: s, burst: new(statusBurst)}.route()
		if (err == nil) != (want != 0) || route.Generation != want {
			t.Fatal("wrong launch route", phase, route.Generation, err)
		}
		if err == nil && (route.Project != s.identity() || route.Service != 1) {
			t.Fatal("wrong route identity", phase)
		}
	}
}

// Visits and spare reads share one series. Only a visit checks the source and
// the job, and both kinds use a challenge of their own.
func TestStatusWarmSeries(t *testing.T) {
	s := openStatusSession(t, "status:restore", statusClaims[0].record)
	host, job := statusLinks(t, s, s)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := serveStatusRecord(ctx, job, s.record, statusSlots(s.phase))
	var steps []string
	errSource := errors.New("changed source")
	var changed error
	guest := &statusGuest{
		session: s, link: host,
		source: func() error { steps = append(steps, "source"); return changed },
		job:    func() error { steps = append(steps, "job"); return nil },
	}

	changed = errSource
	if err := guest.verify(ctx); !errors.Is(err, errSource) || guest.reads != 0 {
		t.Fatal("a changed source reached the guest", guest.reads, err)
	}
	changed, steps = nil, nil
	for range 2 {
		if err := guest.verify(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{"source", "job", "source", "source", "job", "source"}; guest.reads != 2 || !slices.Equal(steps, want) {
		t.Fatal("wrong checks for two visits", guest.reads, steps)
	}
	if err := guest.drain(ctx); err != nil {
		t.Fatal(err)
	}
	if guest.reads != buildstatus.SeriesLimit || len(steps) != 6 {
		t.Fatal("wrong number of spare reads", guest.reads, len(steps))
	}
	got := <-done
	if got.err != nil || len(got.requests) != buildstatus.SeriesLimit {
		t.Fatal("wrong number of reads in the guest", len(got.requests), got.err)
	}
	slices.Sort(got.requests)
	if len(slices.Compact(got.requests)) != buildstatus.SeriesLimit {
		t.Fatal("reused a challenge")
	}
	if err := guest.verify(ctx); !errors.Is(err, relay.ErrProtocol) {
		t.Fatal("read past the end of the series", err)
	}
}

// Two visits share a guest. After it has ended, the same URL boots another.
func TestStatusWarm(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	before := r.evidence(t)
	s := startDemand(t, r, r.warm(4, 3*time.Second).serve)
	s.expect(t, s.head(), demandMissing)
	r.checkGuests(t, 0)

	s.expect(t, s.request(), demandVerified)
	first := r.booted()
	if first == 0 {
		t.Fatal("the guest did not stay for another visit")
	}
	// Refused requests neither end the guest nor use up a visit.
	s.expect(t, s.head(), demandMissing)
	if err := r.read(t.Context()); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal("expected a locked source", err)
	}
	s.expect(t, s.request(), demandVerified)
	if r.booted() != first || len(r.logged(fakeWarm)) != 1 {
		t.Fatal("the second visit got another guest", len(r.logged(fakeWarm)))
	}
	if got := len(r.logged(fakeReads)); got != 2 {
		t.Fatal("expected one read for each visit", got)
	}

	awaitRetired(t, s, r.copies)
	r.checkGuests(t, 1)
	s.expect(t, s.head(), demandMissing)
	r.checkGuests(t, 1)
	if r.evidence(t) != before {
		t.Fatal("the idle guest changed the preparation")
	}

	s.expect(t, s.request(), demandVerified)
	if next := r.booted(); next == 0 || next == first {
		t.Fatal("expected a new guest after the idle one", next)
	}
	s.expect(t, s.request(), demandVerified)
	if err := s.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	r.checkGuests(t, 2)
	if _, err := exchange(s.host, s.request()); err == nil {
		t.Fatal("still listening after the last visit")
	}
	r.checkStored(t, r.entry)
	if r.evidence(t) != before {
		t.Fatal("a visit changed the preparation")
	}
	if err := r.read(t.Context()); err != nil {
		t.Fatal("source not readable by the next owner", err, r.fault())
	}
}

// Visits cannot keep a guest until its launcher exits.
func TestStatusWarmOldGuest(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	const visits = 3
	d := r.warm(visits, time.Hour)
	d.life = time.Nanosecond
	s := startDemand(t, r, d.serve)
	for range visits {
		s.expect(t, s.request(), demandVerified)
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	r.checkGuests(t, visits)
	r.checkStored(t, r.entry)
}

// The idle second starts at the end of the reply. The first client keeps its
// connection open here, and the wait for it must not extend that second.
func TestStatusWarmCutoff(t *testing.T) {
	const late = 10 * time.Millisecond // less than the wait for the client
	for _, tc := range []struct {
		name  string
		life  time.Duration // of the guest, from the first reply
		next  time.Duration // from the first reply to the second request
		end   time.Duration // from the first reply to the end of the guest
		reuse bool
	}{
		{"in time", statusWarmLife, statusWarmIdle - late, 0, true},
		{"idle", statusWarmLife, statusWarmIdle + late, statusWarmIdle, false},
		{"old", statusWarmIdle / 2, statusWarmIdle/2 + late, statusWarmIdle / 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// No step takes time in the bubble, so the reply comes at start.
			synctest.Test(t, func(t *testing.T) {
				s := openStatusSession(t, "status:restore", statusClaims[0].record)
				host, job := statusLinks(t, s, s)
				served := serveStatusRecord(t.Context(), job, s.record, statusSlots(s.phase))
				start, visits := time.Now(), 0
				guest := &statusGuest{
					session: s, link: host, until: start.Add(tc.life),
					source: func() error { return nil },
					job:    func() error { visits++; return nil },
				}
				o := newStatusCloseOffer()
				first := askOffer(t.Context(), o, nil)
				visit := <-o.admitted
				b := &statusBurst{offer: o, left: 2, idle: statusWarmIdle, visit: &visit}
				type ended struct {
					err  error
					took time.Duration
				}
				result := make(chan ended, 1)
				go func() {
					err := b.serve(t.Context(), guest)
					result <- ended{err, time.Since(start)}
				}()
				expectReply(t, first, demandVerified)
				time.Sleep(time.Until(start.Add(tc.next)))
				second := askOffer(t.Context(), o, nil)
				synctest.Wait()

				got := <-result
				if got.err != nil || guest.reads != buildstatus.SeriesLimit {
					t.Fatal("the guest did not end cleanly", guest.reads, got.err)
				}
				if (visits == 2) != tc.reuse {
					t.Fatal("wrong number of visits to this guest", visits)
				}
				if !tc.reuse {
					if got.took != tc.end {
						t.Fatalf("the guest ended after %s, want %s", got.took, tc.end)
					}
					if len(o.admitted) != 1 || b.visit != nil || b.left != 1 {
						t.Fatal("lost the late visit", len(o.admitted), b.left)
					}
					// Stand in for the next guest.
					if err := o.finish(t.Context(), <-o.admitted, nil, false); err != nil {
						t.Fatal(err)
					}
				}
				expectReply(t, second, demandVerified)
				if got := <-served; got.err != nil || len(got.requests) != buildstatus.SeriesLimit {
					t.Fatal("wrong number of reads in the guest", len(got.requests), got.err)
				}
			})
		})
	}
}

// An owner that comes back too late finds the timer and a visit ready at the
// same time. Neither order may give the visit to the old guest or lose it.
func TestStatusWarmLateOwner(t *testing.T) {
	s := openStatusSession(t, "status:restore", statusClaims[0].record)
	host, _ := statusLinks(t, s, s)
	for _, name := range []string{"idle", "old"} {
		t.Run(name, func(t *testing.T) {
			// select picks one of the two at random, so try often.
			for range 64 {
				now := time.Now()
				o, guest := newStatusCloseOffer(), &statusGuest{link: host}
				switch name {
				case "idle":
					o.replied, guest.until = now.Add(-statusWarmIdle), now.Add(time.Hour)
				case "old":
					o.replied, guest.until = now.Add(time.Hour), now
				}
				visit := statusVisit{done: make(chan struct{})}
				o.admitted <- visit
				b := &statusBurst{offer: o, left: 1, idle: statusWarmIdle}
				if more, err := b.next(t.Context(), guest); more || err != nil {
					t.Fatal("reused a guest after its limit", more, err)
				}
				if b.visit == nil {
					select {
					case queued := <-o.admitted:
						b.visit = &queued
					default:
						t.Fatal("lost the late visit")
					}
				}
				if b.visit.done != visit.done || len(o.admitted) != 0 {
					t.Fatal("changed the late visit")
				}
			}
		})
	}
}

// A visit that waits for a delayed owner until the idle time is over gets a
// verified reply from a new guest.
func TestStatusWarmCarried(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	before := r.evidence(t)
	const idle = 200 * time.Millisecond
	s, o := startOffer(t, r, 2, idle)
	var second <-chan string
	first := askOffer(t.Context(), o, func() {
		// The owner runs this, so it cannot take the visit before the end.
		second = askOffer(t.Context(), o, nil)
		for len(o.admitted) == 0 && t.Context().Err() == nil {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(idle)
	})
	expectReply(t, first, demandVerified)
	expectReply(t, second, demandVerified)
	if err := s.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	r.checkGuests(t, 2)
	r.checkStored(t, r.entry)
	if r.evidence(t) != before {
		t.Fatal("a visit changed the preparation")
	}
}

// A handler can be slow between its claim and the handoff of its visit. An
// owner whose guest ends uncleanly at that time must still answer it.
func TestStatusWarmHandoff(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeUnclean)
	before := r.evidence(t)
	ending, release := r.holdEnding(t)
	s, o := startOffer(t, r, 2, 100*time.Millisecond)
	expectReply(t, askOffer(t.Context(), o, nil), demandVerified)
	select {
	case <-ending:
	case <-s.done:
		t.Fatal("the owner ended with its idle guest", s.err, r.fault())
	}

	// A full queue holds the handler after its claim. The owner never sees
	// this entry, because it takes no visit while it ends a guest.
	conn := newReplyConn(t)
	conn.write = func(p []byte) (int, error) { return len(p), nil }
	o.admitted <- statusVisit{conn: conn, done: make(chan struct{})}
	unblock := func() {
		select {
		case <-o.admitted:
		default:
		}
	}
	t.Cleanup(unblock) // before the cleanup that waits for the owner
	reply := askOffer(t.Context(), o, nil)
	for limit := time.Now().Add(10 * time.Second); !o.busy.Load(); time.Sleep(time.Millisecond) {
		if time.Now().After(limit) {
			t.Fatal("the request was not admitted")
		}
	}
	if o.mu.TryLock() {
		o.mu.Unlock()
		t.Fatal("the owner can end admission between a claim and its handoff")
	}

	close(release)
	awaitRetired(t, s, r.copies)
	select {
	case <-s.done:
		t.Fatal("the owner ended beside an admitted visit", s.err)
	case <-time.After(100 * time.Millisecond):
	}
	unblock()
	expectReply(t, reply, demandFailed)
	if err := s.wait(t); err == nil {
		t.Fatal("expected a failed session")
	}
	expectReply(t, askOffer(t.Context(), o, nil), demandBusy)
	r.checkGuests(t, 1)
	r.checkStored(t, r.entry)
	if r.evidence(t) != before {
		t.Fatal("a visit changed the preparation")
	}
}

// A failure without a waiting visit ends admission too. A later request gets
// a refusal and never waits for an owner that is gone.
func TestStatusWarmClosed(t *testing.T) {
	errEnd := errors.New("unclean end")
	o := newStatusCloseOffer()
	b := &statusBurst{offer: o, left: 1}
	if err := b.fail(t.Context(), errEnd); err != errEnd {
		t.Fatal("changed the failure", err)
	}
	expectReply(t, askOffer(t.Context(), o, nil), demandBusy)
	if len(o.admitted) != 0 {
		t.Fatal("admitted a visit after the end")
	}
}

// The owner samples the power state only for a live boot. A Mac that sleeps
// between two guests does not end the session, and the next guest starts with
// the new state.
func TestStatusWarmSleepBetween(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	before := r.evidence(t)
	var slept atomic.Bool
	var samples atomic.Int32
	r.power = func() (powerState, error) {
		samples.Add(1)
		state, err := steadyPower()
		if slept.Load() {
			state.wake = "later"
		}
		return state, err
	}
	s := startDemand(t, r, r.warm(2, 100*time.Millisecond).serve)
	s.expect(t, s.request(), demandVerified)
	awaitRetired(t, s, r.copies)
	first := samples.Load()
	slept.Store(true)
	s.expect(t, s.head(), demandMissing)
	if got := samples.Load(); first == 0 || got != first {
		t.Fatal("sampled the power state without a guest", first, got)
	}
	s.expect(t, s.request(), demandVerified)
	if err := s.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	r.checkGuests(t, 2)
	r.checkStored(t, r.entry)
	if r.evidence(t) != before {
		t.Fatal("a visit changed the preparation")
	}
}

// A visit that arrives during a shutdown waits for it. It gets a new guest,
// or the failure of the old one.
func TestStatusWarmWake(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	for _, tc := range []struct {
		name  string
		mode  uint32
		reply string
		boots int
	}{
		{"clean end", fakeStored, demandVerified, 2},
		{"unclean end", fakeUnclean, demandFailed, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatusReader(t, bundle, kernel, tc.mode)
			before := r.evidence(t)
			ending, release := r.holdEnding(t)
			s := startDemand(t, r, r.warm(2, 100*time.Millisecond).serve)
			s.expect(t, s.request(), demandVerified)
			select {
			case <-ending:
			case <-s.done:
				t.Fatal("the owner ended with its idle guest", s.err, r.fault())
			}

			type answer struct {
				reply string
				err   error
			}
			answers := make(chan answer, 2)
			for range cap(answers) {
				go func() {
					reply, err := exchange(s.host, s.request())
					answers <- answer{reply, err}
				}()
			}
			// The other one is still waiting, so exactly one was admitted.
			if got := <-answers; got.err != nil || got.reply != demandBusy {
				t.Fatalf("expected a busy reply: %q %v", got.reply, got.err)
			}
			if got := len(r.logged(fakeWarm)); got != 1 {
				t.Fatal("booted beside the guest that was ending", got)
			}
			close(release)
			if got := <-answers; got.err != nil || got.reply != tc.reply {
				t.Fatalf("waiting visit got %q %v %s", got.reply, got.err, r.fault())
			}
			if err := s.wait(t); (err == nil) != (tc.reply == demandVerified) {
				t.Fatal("wrong result of the session", err, r.fault())
			}
			r.checkGuests(t, tc.boots)
			r.checkStored(t, r.entry)
			if r.evidence(t) != before {
				t.Fatal("a visit changed the preparation")
			}
		})
	}
}

// Every case has one guest and must end the session. A verified reply that a
// client already has never turns a later failure into a success.
func TestStatusWarmFailures(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	errLost := errors.New("reservation lost")
	const soon, long = time.Second, 5 * time.Second
	for _, tc := range []struct {
		name     string
		mode     uint32
		visits   int  // asked for by the caller
		verified int  // replies before the fault
		next     bool // one more visit, which must fail
		idle     time.Duration
		want     error
	}{
		{"first read", fakeOther, 2, 0, true, long, errStatusReply},
		{"later read", fakeOther + fakeLater, 3, 1, true, long, errStatusReply},
		{"lost reply", fakeLost + fakeLater, 3, 1, true, long, nil},
		{"extra job", fakeExtraJob + 2*fakeLater, 3, 1, true, long, errStatusJob},
		{"spare read", fakeOther + 2*fakeLater, 3, 2, false, soon, errStatusReply},
		{"last spare read", fakeOther + (buildstatus.SeriesLimit-1)*fakeLater, 2, 2, false, long, errStatusReply},
		{"unclean exit", fakeUnclean, 2, 2, false, long, nil},
		{"replaced copy", fakeReplaced, 2, 2, false, long, recovery.ErrInvalid},
		{"changed checkout", fakeStored, 3, 1, true, long, composeplan.ErrIdentity},
		{"changed checkout while idle", fakeStored, 3, 1, false, soon, composeplan.ErrIdentity},
		{"replaced source", fakeStored, 3, 1, true, long, errStatusEvidence},
		{"replaced source while idle", fakeStored, 3, 1, false, soon, errStatusEvidence},
		{"suspend", fakeStored, 3, 1, true, long, session.ErrRetired},
		{"suspend while idle", fakeStored, 3, 1, false, soon, session.ErrRetired},
		{"lost guest", fakeStored, 3, 1, false, long, errStatusGuest},
		{"lost port", fakeStored, 3, 1, false, long, errLost},
		{"canceled", fakeStored, 3, 1, false, long, context.Canceled},
		{"deadline", fakeStored, 3, 1, false, time.Hour, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatusReader(t, bundle, kernel, tc.mode)
			before := r.evidence(t)
			disk := filepath.Join(r.journal, "volume.img")
			compose := filepath.Join(r.root, "compose.yaml")
			_, restore := keepFile(t, compose)
			journal, err := os.Stat(r.journal)
			if err != nil {
				t.Fatal(err)
			}
			aside := filepath.Join(physicalTemp(t), "original")

			var suspended atomic.Bool
			port := make(chan error, 1)
			d := r.warm(tc.visits, tc.idle)
			d.power = func() (powerState, error) {
				state, err := steadyPower()
				if suspended.Load() {
					state.wake = "later"
				}
				return state, err
			}
			d.reserve = func(service forward.Service, number int) (demandPort, error) {
				p, err := reserveDemand(service, number)
				if err != nil {
					return nil, err
				}
				return lostPort{p, port}, nil
			}
			if tc.name == "deadline" {
				d.limit = 6 * time.Second
			}
			s := startDemand(t, r, d.serve)
			for range tc.verified {
				s.expect(t, s.request(), demandVerified)
			}

			switch tc.name {
			case "changed checkout", "changed checkout while idle":
				writeTrialFile(t, compose, []byte("services: {}\n"))
			case "replaced source", "replaced source while idle":
				// The same bytes in another file are not the original disk.
				if err := swapFile(disk, aside); err != nil {
					t.Fatal(err)
				}
			case "suspend", "suspend while idle":
				suspended.Store(true)
			case "lost guest":
				pid := r.booted()
				if pid == 0 {
					t.Fatal("the guest did not stay for another visit")
				}
				if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
					t.Fatal(err)
				}
			case "lost port":
				port <- errLost
			case "canceled":
				s.cancel()
			}
			if tc.next {
				s.expect(t, s.request(), demandFailed)
			}
			err = s.wait(t)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a failed session", err, r.fault())
			}
			r.checkRemoved(t)
			pids := r.logged(fakeWarm)
			if len(pids) != 1 {
				t.Fatal("wrong number of boots", len(pids))
			}
			if pid, err := strconv.Atoi(pids[0]); err != nil || syscall.Kill(pid, 0) != syscall.ESRCH {
				t.Fatal("launcher still running", err)
			}

			// Undo only the change that this test made.
			switch tc.name {
			case "changed checkout", "changed checkout while idle":
				restore()
			case "replaced source", "replaced source while idle":
				if err := errors.Join(os.Rename(aside, disk), os.Chtimes(r.journal, time.Time{}, journal.ModTime())); err != nil {
					t.Fatal(err)
				}
			}
			r.checkStored(t, r.entry)
			if r.evidence(t) != before {
				t.Fatal("failed session changed the preparation")
			}
			if tc.mode == fakeStored {
				if err := r.read(t.Context()); err != nil {
					t.Fatal("source not readable by the next owner", err, r.fault())
				}
			}
		})
	}
}

// Real guests answer two visits in a row and one after the idle shutdown. The
// times in the log are from one run and do not show a distribution.
func TestStatusWarmVM(t *testing.T) {
	r := newStatusVM(t)
	before := r.evidence(t)

	t.Run("owner", func(t *testing.T) {
		boots := r.countBoots(t)
		s := startDemand(t, r, r.warm(3, statusWarmIdle).serve)
		visit := func(name string, want int) {
			t.Helper()
			start := time.Now()
			s.expect(t, s.request(), demandVerified)
			t.Logf("%s visit took %v", name, time.Since(start).Round(time.Millisecond))
			if got := boots(); got != want {
				t.Fatal("wrong number of guests", got, want)
			}
		}
		s.expect(t, s.head(), demandMissing)
		if boots() != 0 {
			t.Fatal("a refused request started a guest")
		}
		visit("cold", 1)
		visit("warm", 1)
		start := time.Now()
		awaitRetired(t, s, r.copies)
		t.Logf("the idle guest was gone after %v", time.Since(start).Round(time.Millisecond))
		visit("next cold", 2)
		start = time.Now()
		if err := s.wait(t); err != nil {
			t.Fatal(err)
		}
		t.Logf("the session ended %v after its last reply", time.Since(start).Round(time.Millisecond))
		r.checkRemoved(t)
		r.checkStored(t, r.entry)
		if r.evidence(t) != before {
			t.Fatal("a visit changed the preparation")
		}
	})

	// The ordinary CLI and its private helper must do the same. The helper
	// names each copy of the disk after its own process.
	t.Run("CLI", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		// The session above can keep its port busy, so use a new preparation.
		h := serveHelper{statusTrial: newStatusTrial(t), ctx: ctx, work: physicalTemp(t), bundle: r.bundle, kernel: r.kernel, entry: r.entry}
		if err := createStatus(ctx, h.root, h.base, h.bundle, h.kernel, h.entry, macPower); err != nil {
			t.Fatal(err)
		}
		before := h.evidence(t)
		cli := filepath.Join(h.work, "stackfork")
		build := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", cli, "../../../cmd/stackfork")
		build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOENV=off", "GOWORK=off", "GOFLAGS=", "GOPROXY=off", "CGO_ENABLED=0")
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build the CLI: %v\n%s", err, out)
		}
		helper, err := os.ReadFile(filepath.Join(h.bundle, "stackfork-guest"))
		if err != nil {
			t.Fatal(err)
		}

		out, w := servePipe(t)
		p := &serveProcess{done: make(chan struct{})}
		p.cmd = exec.Command(cli, "doctor", "--guest-status-serve", "--visits", "3", "--warm", h.root, h.base, h.bundle, digest(helper), h.kernel)
		p.cmd.Dir, p.cmd.Env = h.work, []string{}
		p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = strings.NewReader(h.entry), w, &p.stderr
		if err := p.cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// Nothing may fail the test before the CLI has its wait and cleanup.
		go func() {
			defer close(p.done)
			p.err = p.cmd.Wait()
		}()
		t.Cleanup(func() {
			// The CLI needs up to eight seconds to stop its helper.
			p.cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-p.done:
			case <-time.After(15 * time.Second):
				p.cmd.Process.Kill()
				<-p.done
			}
		})
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		s := h.published(t, out)
		s.done = p.done
		children, err := exec.Command("/usr/bin/pgrep", "-P", strconv.Itoa(p.cmd.Process.Pid)).Output()
		child, atoi := strconv.Atoi(strings.TrimSpace(string(children)))
		if err != nil || atoi != nil {
			t.Fatal("expected one helper", err, atoi)
		}
		copies := func() []string { return processCopies(t, child) }
		checkWarmVisits(t, h, s, copies)
		// wait looks for copies of the CLI itself, but its helper makes them.
		p.wait(t, 0, "")
		if left := copies(); len(left) != 0 {
			t.Fatal("the helper of the CLI kept its copy of the disk", left)
		}
		checkRest(t, out, "status record verified on 3 visits\n")
		h.checkStored(t, h.entry)
		if h.evidence(t) != before {
			t.Fatal("the CLI changed the preparation")
		}
	})
}

// checkWarmVisits makes two visits in a row and one after the idle shutdown
// to a helper process. Its copies on disk count its boots.
func checkWarmVisits(t *testing.T, h serveHelper, s *statusServer, copies func() []string) {
	t.Helper()
	if len(copies()) != 0 {
		t.Fatal("a guest started before the first visit")
	}
	guest := func() string {
		t.Helper()
		h.visit(t, s, demandVerified)
		found := copies()
		if len(found) != 1 {
			t.Fatal("expected one private copy after a visit", len(found))
		}
		return found[0]
	}
	first := guest()
	if guest() != first {
		t.Fatal("the second visit got another guest")
	}
	awaitRetired(t, s, copies)
	h.visit(t, s, demandVerified)
	// This guest ends without an idle second, so its copy can be gone.
	if found := copies(); slices.Contains(found, first) {
		t.Fatal("reused the copy of the idle guest")
	}
}
