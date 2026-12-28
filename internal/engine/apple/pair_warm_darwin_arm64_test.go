//go:build enginevm

package apple

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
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

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func TestPairWarmLimits(t *testing.T) {
	warm := newPairTrial()
	if warm.lease != time.Second || warm.life != 8*time.Second || warm.visits != 11*time.Second || warm.limit != 90*time.Second {
		t.Error("wrong limits for a warm session", warm.lease, warm.life, warm.visits, warm.limit)
	}
	// The launcher exits after 15 seconds by itself.
	if pairWarmLife >= pairVisitLimit || pairVisitLimit > 11*time.Second || pairLifetime != 20*time.Second {
		t.Error("a late visit takes the time of the shutdown")
	}
}

// Each phase follows exactly one finished form, as for a reopen, and has no
// sleep, no withdrawal and no name that the launcher could take for another.
func TestPairWarmPhase(t *testing.T) {
	phases := map[string][2]uint64{probe.PairWarm: {5, 5}, probe.PairWarmIdle: {6, 5}}
	for phase, valid := range phases {
		if !probe.Warms(phase) || !probe.Reopens(phase) || !probe.PairRoutes(phase) || probe.WakeTarget(phase) != -1 || probe.Withdrawn(phase) != -1 {
			t.Fatal("wrong profile of a warm boot", phase)
		}
		for first := uint64(1); first <= 11; first++ {
			for second := uint64(1); second <= 11; second++ {
				owners := pairOwners(first)
				owners[1].Generation = second
				data, err := binary.Append(nil, binary.BigEndian, owners)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := probe.DecodePair(phase, data); (err == nil) != (valid == [2]uint64{first, second}) {
					t.Fatal("wrong generations for a warm boot", phase, first, second, err)
				}
			}
		}
	}
	for _, other := range []string{
		probe.PairCreate, probe.PairResume, probe.PairHTTP, probe.PairIdle, probe.PairConcurrent, probe.PairStopMain, probe.PairStopTopic,
		probe.PairWakeMain, probe.PairWakeTopic, probe.PairVerify, probe.PairReopen, probe.PairReopenIdle,
	} {
		if probe.Warms(other) {
			t.Error("another phase repeats its reads", other)
		}
		for phase := range phases {
			if strings.Contains(phase, other) || strings.Contains(other, phase) {
				t.Error("one name contains the other", phase, other)
			}
		}
	}
}

// Both ends of a warm boot get four turns for each project and no successor. No
// other phase shares its profile.
func TestPairWarmProfile(t *testing.T) {
	open := func(host, guest string) (h, g *relay.Projects, owners probe.PairDisk) {
		t.Helper()
		owners = pairOwners(5)
		a, b := net.Pipe()
		key := relay.NewKey()
		h, err := owners.Open(host, a, relay.Host, key)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { h.Close() })
		if g, err = owners.Open(guest, b, relay.Guest, key); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { g.Close() })
		return h, g, owners
	}
	h, g, owners := open(probe.PairWarm, probe.PairWarm)
	echo := func(_ context.Context, p []byte) ([]byte, error) { return p, nil }
	for turn := range relay.ProjectReads + 1 {
		for i := range owners {
			successor := owners.Route(i)
			successor.Generation++
			if _, err := h.Call(t.Context(), successor, []byte("x")); err != relay.ErrProtocol {
				t.Fatal("called a successor", i, err)
			}
			if turn == relay.ProjectReads {
				if _, err := h.Call(t.Context(), owners.Route(i), []byte("x")); err != relay.ErrProtocol {
					t.Fatal("read past the end of the series", i, err)
				}
				continue
			}
			done := make(chan error, 1)
			go func() { done <- g.Respond(t.Context(), owners.Route(i), echo) }()
			if got, err := h.Call(t.Context(), owners.Route(i), []byte("x")); err != nil || string(got) != "x" {
				t.Fatal("wrong reply", turn, i, err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, other := range []string{probe.PairReopen, probe.PairHTTP, probe.PairIdle} {
		for _, phases := range [][2]string{{probe.PairWarm, other}, {other, probe.PairWarm}} {
			h, g, _ := open(phases[0], phases[1])
			if _, err := h.Write([]byte("control")); err != nil {
				t.Fatal(err)
			}
			if _, err := g.Read(make([]byte, 1)); err != relay.ErrProtocol {
				t.Fatal("accepted the profile of another phase", phases, err)
			}
		}
	}
}

// pairBench is the owner of a warm session with two offers, but without ports,
// files or a guest. It records every check and read of the owner in order.
type pairBench struct {
	*pairBurst
	offers [2]*statusOffer
	life   time.Duration
	lost   chan struct{}
	fault  atomic.Pointer[pairBenchFault]
	steps  []string // only for the owner, or after its end
	guests atomic.Int32
	live   atomic.Int32
	after  func() error // the end of a guest, if set
}

// pairBenchFault ends one later step. Without an error the step still succeeds.
type pairBenchFault struct {
	step string
	skip int // this many of them succeed first
	err  error
	then func() // runs in the step, if set
}

func newPairBench(visits int) *pairBench {
	b := &pairBench{life: pairWarmLife, lost: make(chan struct{})}
	for i, target := range []string{"/first", "/second"} {
		b.offers[i] = &statusOffer{host: pairHost(20000 + i), target: target, admitted: make(chan statusVisit, 1)}
	}
	b.offers[1].first = b.offers[0]
	server := &pairServer{current: func() error { return b.step("source") }}
	b.pairBurst = &pairBurst{server: server, offer: b.offers[0], left: visits, idle: pairWarmIdle}
	return b
}

func (b *pairBench) step(name string) error {
	b.steps = append(b.steps, name)
	fault := b.fault.Load()
	if fault == nil || fault.step != name {
		return nil
	}
	if fault.skip > 0 {
		fault.skip--
		return nil
	}
	b.fault.Store(nil)
	if fault.then != nil {
		fault.then()
	}
	return fault.err
}

func (b *pairBench) guest() *pairWarmGuest {
	return &pairWarmGuest{
		read: func(ctx context.Context, i int) error { return errors.Join(b.step(fmt.Sprint("read ", i)), ctx.Err()) },
		jobs: func(ctx context.Context) error { return errors.Join(b.step("jobs"), ctx.Err()) },
		lost: b.lost, until: time.Now().Add(b.life),
	}
}

// boot stands in for one launch. Two of them may never overlap.
func (b *pairBench) boot(ctx context.Context) error {
	if b.live.Add(1) != 1 {
		return errors.New("two guests at a time")
	}
	defer b.live.Add(-1)
	b.guests.Add(1)
	if err := b.serve(ctx, b.guest()); err != nil {
		return err
	}
	if b.after != nil {
		return b.after()
	}
	return nil
}

// start runs the whole session. The channel gets its only result.
func (b *pairBench) start(ctx context.Context) <-chan error {
	result := make(chan error, 1)
	go func() { result <- b.run(ctx, b.boot) }()
	return result
}

// ask sends the exact request of one URL on a new connection. The client reads to
// the end and never closes first.
func (b *pairBench) ask(ctx context.Context, i int, tap closeTap) <-chan string {
	own, peer := net.Pipe()
	tap.Conn = own
	conn, offer := &statusCloseConn{tap}, b.offers[i]
	go func() {
		defer own.Close()
		offer.serve(ctx, forward.Route{}, conn)
	}()
	reply := make(chan string, 1)
	go func() {
		defer peer.Close()
		_, _ = io.WriteString(peer, "GET "+offer.target+" HTTP/1.1\r\nHost: "+offer.host+"\r\n\r\n")
		got, _ := io.ReadAll(peer)
		reply <- string(got)
	}()
	return reply
}

// closed requires that neither URL admits a request.
func (b *pairBench) closed(t *testing.T) {
	t.Helper()
	for i := range b.offers {
		expectReply(t, b.ask(t.Context(), i, closeTap{}), demandBusy)
	}
}

// One reply of a guest covers these steps. Its shutdown needs the others, with
// the reads that no visit used in between.
var (
	pairVisitSteps = []string{"source", "read 0", "source", "source", "read 1", "source"}
	pairCheckSteps = []string{"jobs", "source"}
	pairSpareSteps = []string{"read 0", "read 1"}
)

// guestSteps lists the steps of one whole guest with this many visits.
func guestSteps(visits int) []string {
	return slices.Concat(slices.Repeat(pairVisitSteps, visits), pairCheckSteps,
		slices.Repeat(pairSpareSteps, relay.ProjectReads-visits), pairCheckSteps)
}

// Every visit makes all of its checks again, and every guest uses its whole series.
func TestPairWarmSteps(t *testing.T) {
	for visits := 1; visits <= pairVisitsMax; visits++ {
		synctest.Test(t, func(t *testing.T) {
			b := newPairBench(visits)
			result := b.start(t.Context())
			for turn := range visits {
				expectReply(t, b.ask(t.Context(), turn%2, closeTap{}), pairVerifiedReply)
			}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			// The session checks the source before and after each boot too.
			want := slices.Concat([]string{"source"}, guestSteps(visits), []string{"source"})
			if b.guests.Load() != 1 || !slices.Equal(b.steps, want) {
				t.Fatal("wrong steps", visits, b.guests.Load(), b.steps)
			}
			b.closed(t)
		})
	}
}

// The idle second starts at the end of the reply, whichever URL gets the next
// visit. The first client keeps its connection open, and the wait for it must not
// extend that second.
func TestPairWarmCutoff(t *testing.T) {
	const late = 10 * time.Millisecond // less than the wait for the client
	for _, tc := range []struct {
		name  string
		life  time.Duration // of the guest, from the first reply
		next  time.Duration // from the first reply to the second request
		end   time.Duration // from the first reply to the end of the guest
		reuse bool
	}{
		{"in_time", pairWarmLife, pairWarmIdle - late, 0, true},
		{"idle", pairWarmLife, pairWarmIdle + late, pairWarmIdle, false},
		{"old", pairWarmIdle / 2, pairWarmIdle/2 + late, pairWarmIdle / 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// No step takes time in the bubble, so the reply comes at start.
			synctest.Test(t, func(t *testing.T) {
				b := newPairBench(2)
				b.life = tc.life
				first := b.ask(t.Context(), 0, closeTap{})
				visit := <-b.offer.admitted
				b.visit = &visit
				type ended struct {
					err  error
					took time.Duration
				}
				start, result := time.Now(), make(chan ended, 1)
				go func() {
					err := b.boot(t.Context())
					result <- ended{err, time.Since(start)}
				}()
				expectReply(t, first, pairVerifiedReply)
				time.Sleep(time.Until(start.Add(tc.next)))
				second := b.ask(t.Context(), 1, closeTap{})
				synctest.Wait()

				got, visits := <-result, 1
				if tc.reuse {
					visits = 2
				}
				if got.err != nil || !slices.Equal(b.steps, guestSteps(visits)) {
					t.Fatal("the guest did not end cleanly", got.err, b.steps)
				}
				if !tc.reuse {
					if got.took != tc.end {
						t.Fatalf("the guest ended after %s, want %s", got.took, tc.end)
					}
					if len(b.offer.admitted) != 1 || b.visit != nil || b.left != 1 {
						t.Fatal("lost the late visit", len(b.offer.admitted), b.left)
					}
					// Stand in for the next guest.
					if err := confirmPairVisit(t.Context(), <-b.offer.admitted, nil); err != nil {
						t.Fatal(err)
					}
				}
				expectReply(t, second, pairVerifiedReply)
			})
		})
	}
}

// An owner that comes back too late finds the timer and a visit ready at the same
// time. Neither order may give the visit to the old guest or lose it.
func TestPairWarmLateOwner(t *testing.T) {
	for _, name := range []string{"idle", "old"} {
		t.Run(name, func(t *testing.T) {
			// select picks one of the two at random, so try often.
			for range 64 {
				now, b := time.Now(), newPairBench(1)
				guest := b.guest()
				if name == "idle" {
					b.offer.replied, guest.until = now.Add(-pairWarmIdle), now.Add(time.Hour)
				} else {
					b.offer.replied, guest.until = now.Add(time.Hour), now
				}
				visit := statusVisit{done: make(chan struct{})}
				b.offer.admitted <- visit
				if more, err := b.next(t.Context(), guest); more || err != nil {
					t.Fatal("reused a guest after its limit", more, err)
				}
				if b.visit == nil {
					select {
					case queued := <-b.offer.admitted:
						b.visit = &queued
					default:
						t.Fatal("lost the late visit")
					}
				}
				if b.visit.done != visit.done || len(b.offer.admitted) != 0 {
					t.Fatal("changed the late visit")
				}
			}
		})
	}
}

// Both URLs stay busy until the whole reply is written, and only then the idle
// second starts.
func TestPairWarmBlockedReply(t *testing.T) {
	const slow, idle = 1500 * time.Millisecond, pairWarmIdle - 10*time.Millisecond
	for i, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newPairBench(2)
				result := b.start(t.Context())
				blocked := b.ask(t.Context(), i, closeTap{write: func(conn net.Conn, reply []byte) (int, error) {
					time.Sleep(slow)
					return conn.Write(reply)
				}})
				synctest.Wait()
				b.closed(t)
				// Longer than an idle guest would stay.
				time.Sleep(pairWarmIdle + 100*time.Millisecond)
				b.closed(t)
				if b.guests.Load() != 1 || b.live.Load() != 1 {
					t.Fatal("the guest ended during its reply", b.guests.Load(), b.live.Load())
				}
				time.Sleep(slow - pairWarmIdle - 100*time.Millisecond + idle)
				expectReply(t, b.ask(t.Context(), 1-i, closeTap{}), pairVerifiedReply)
				expectReply(t, blocked, pairVerifiedReply)
				if err := <-result; err != nil {
					t.Fatal(err)
				}
				if b.guests.Load() != 1 {
					t.Fatal("the idle time started before the end of the reply", b.guests.Load())
				}
			})
		})
	}
}

// Without a whole reply the session ends. The guest makes no spare read, and no
// URL opens again, although visits are left.
func TestPairWarmUnsentReply(t *testing.T) {
	errWrite := errors.New("write")
	for _, tc := range []struct {
		name  string
		write func(cancel func(), conn net.Conn, reply []byte) (int, error)
		want  error
	}{
		{"failed", func(func(), net.Conn, []byte) (int, error) { return 0, errWrite }, errWrite},
		{"short", func(_ func(), conn net.Conn, reply []byte) (int, error) { return conn.Write(reply[:len(reply)/2]) }, io.ErrShortWrite},
		{"canceled", func(cancel func(), conn net.Conn, reply []byte) (int, error) {
			defer cancel()
			return conn.Write(reply)
		}, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newPairBench(3)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := b.start(ctx)
				reply := b.ask(t.Context(), 1, closeTap{write: func(conn net.Conn, p []byte) (int, error) { return tc.write(cancel, conn, p) }})
				if err := <-result; !errors.Is(err, tc.want) {
					t.Fatalf("got %v, want %v", err, tc.want)
				}
				<-reply
				if want := slices.Concat([]string{"source"}, pairVisitSteps); b.guests.Load() != 1 || !slices.Equal(b.steps, want) {
					t.Fatal("went on after an unsent reply", b.guests.Load(), b.steps)
				}
				b.closed(t)
			})
		})
	}
}

// Clients at both URLs want the last credit of a warm guest. One of them gets it.
func TestPairWarmLastVisit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newPairBench(2)
		result := b.start(t.Context())
		expectReply(t, b.ask(t.Context(), 0, closeTap{}), pairVerifiedReply)
		const callers = 8
		var replies []<-chan string
		for i := range callers {
			replies = append(replies, b.ask(t.Context(), i%2, closeTap{}))
		}
		verified := 0
		for _, reply := range replies {
			switch got := <-reply; got {
			case pairVerifiedReply:
				verified++
			case demandBusy:
			default:
				t.Fatal("unexpected reply", len(got))
			}
		}
		if err := <-result; err != nil || verified != 1 || b.guests.Load() != 1 {
			t.Fatal("expected one last visit", verified, b.guests.Load(), err)
		}
		b.closed(t)
	})
}

// Each fault comes after a verified reply. It ends the session at the next visit,
// at the end of the idle second or during the shutdown, and is never tried again.
func TestPairWarmChecks(t *testing.T) {
	errStep := errors.New("step")
	for _, tc := range []struct {
		name, step string
		skip       int
		visit      bool // a second visit comes in time and must fail
		steps      int  // after the first reply
	}{
		{"source_before_a_later_visit", "source", 0, true, 1},
		{"first_value_of_a_later_visit", "read 0", 0, true, 2},
		{"second_value_of_a_later_visit", "read 1", 0, true, 5},
		{"source_after_a_later_visit", "source", 3, true, 6},
		{"jobs_of_an_idle_guest", "jobs", 0, false, 1},
		{"source_of_an_idle_guest", "source", 0, false, 2},
		{"spare_read", "read 1", 1, false, 6},
		{"last_spare_read", "read 1", 2, false, 8},
		{"jobs_after_the_spare_reads", "jobs", 1, false, 9},
		{"source_after_the_spare_reads", "source", 1, false, 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newPairBench(3)
				// The first reply comes without a delay. Its client sees the end of
				// the connection a little later.
				began, result := time.Now(), b.start(t.Context())
				expectReply(t, b.ask(t.Context(), 0, closeTap{}), pairVerifiedReply)
				b.fault.Store(&pairBenchFault{step: tc.step, skip: tc.skip, err: errStep})
				if tc.visit {
					expectReply(t, b.ask(t.Context(), 1, closeTap{}), demandFailed)
				}
				if err := <-result; !errors.Is(err, errStep) {
					t.Fatal("expected the failed step", err)
				}
				if took := time.Since(began); !tc.visit && took != pairWarmIdle {
					t.Fatal("the guest did not end with its idle second", took)
				}
				if got := len(b.steps) - 1 - len(pairVisitSteps); got != tc.steps || b.guests.Load() != 1 {
					t.Fatal("wrong number of steps after the reply", got, b.guests.Load())
				}
				b.closed(t)
			})
		})
	}
}

// The end of the guest or of the call wins over a wait and over a late answer.
func TestPairWarmEnded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		during bool // the last check of a later visit still succeeds
		end    func(b *pairBench, cancel func())
		want   error
		reply  string // for that visit
	}{
		{"lost_while_idle", false, func(b *pairBench, _ func()) { close(b.lost) }, errPairGuest, ""},
		{"canceled_while_idle", false, func(_ *pairBench, cancel func()) { cancel() }, context.Canceled, ""},
		{"lost_during_a_visit", true, func(b *pairBench, _ func()) { close(b.lost) }, errPairGuest, demandFailed},
		{"canceled_during_a_visit", true, func(_ *pairBench, cancel func()) { cancel() }, context.Canceled, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newPairBench(3)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				result := b.start(ctx)
				expectReply(t, b.ask(ctx, 1, closeTap{}), pairVerifiedReply)
				synctest.Wait()
				began := time.Now()
				if tc.during {
					// The last step of a visit is the fourth check of the source.
					b.fault.Store(&pairBenchFault{step: "source", skip: 3, then: func() { tc.end(b, cancel) }})
					expectReply(t, b.ask(ctx, 0, closeTap{}), tc.reply)
				} else {
					tc.end(b, cancel)
				}
				if err := <-result; !errors.Is(err, tc.want) {
					t.Fatal("wrong end of the session", err)
				}
				if took := time.Since(began); took >= pairWarmIdle || b.guests.Load() != 1 {
					t.Fatal("the owner waited for the idle second", took, b.guests.Load())
				}
				b.closed(t)
			})
		})
	}
	// The time for the visits also covers a visit in progress.
	t.Run("deadline_during_a_visit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			b := newPairBench(3)
			visits, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				result <- b.run(t.Context(), func(context.Context) error { return b.boot(visits) })
			}()
			expectReply(t, b.ask(t.Context(), 0, closeTap{}), pairVerifiedReply)
			b.fault.Store(&pairBenchFault{step: "read 1", then: func() { time.Sleep(time.Second) }})
			expectReply(t, b.ask(t.Context(), 1, closeTap{}), demandFailed)
			if err := <-result; !errors.Is(err, context.DeadlineExceeded) || b.guests.Load() != 1 {
				t.Fatal("accepted a late answer", b.guests.Load(), err)
			}
			b.closed(t)
		})
	})
}

// A visit that comes while a guest ends waits for it. It gets a new guest or the
// failure of the old one, and every other request is refused.
func TestPairWarmRetirement(t *testing.T) {
	errEnd := errors.New("unclean end")
	for _, tc := range []struct {
		name   string
		end    error
		reply  string
		guests int32
	}{
		{"clean_end", nil, pairVerifiedReply, 2},
		{"unclean_end", errEnd, demandFailed, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := newPairBench(2)
				release := make(chan error)
				b.after = func() error { return <-release }
				result := b.start(t.Context())
				expectReply(t, b.ask(t.Context(), 0, closeTap{}), pairVerifiedReply)
				time.Sleep(pairWarmIdle + time.Millisecond)
				synctest.Wait()
				waiting := b.ask(t.Context(), 1, closeTap{})
				synctest.Wait()
				b.closed(t)
				if b.guests.Load() != 1 || b.live.Load() != 1 || len(b.offer.admitted) != 1 {
					t.Fatal("the visit did not wait for the old guest", b.guests.Load(), b.live.Load(), len(b.offer.admitted))
				}
				release <- tc.end
				expectReply(t, waiting, tc.reply)
				if tc.end == nil {
					release <- nil
				}
				if err := <-result; !errors.Is(err, tc.end) {
					t.Fatal("wrong result of the session", err)
				}
				if b.guests.Load() != tc.guests {
					t.Fatal("wrong number of guests", b.guests.Load())
				}
				b.closed(t)
			})
		})
	}
}

// newPairWarm is a warm session on a finished pair without a real guest.
func newPairWarm(t *testing.T, bundle, kernel string, idle bool, visits int) *pairReopening {
	t.Helper()
	r := newPairReopening(t, bundle, kernel, idle)
	r.turns, r.stay, r.phase = visits, true, probe.PairWarm
	if idle {
		r.phase = probe.PairWarmIdle
	}
	// Only a test that waits for the end of an idle guest makes this shorter.
	r.lease, r.life = time.Minute, time.Minute
	return r
}

func (r *pairReopening) logged(name string) []string {
	data, _ := os.ReadFile(filepath.Join(r.temp, name))
	return strings.Fields(string(data))
}

func (r *pairReopening) copies(t *testing.T) int {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(r.temp, "sf-reopen-*"))
	if err != nil {
		t.Fatal(err)
	}
	return len(found)
}

// checkLive requires one live guest with its copy, after this many boots and with
// two reads for each visit since the last boot.
func (r *pairReopening) checkLive(t *testing.T, boots, visits int) {
	t.Helper()
	reads := (boots-1)*2*relay.ProjectReads + 2*visits
	if got := pairBoots(t, r.temp); len(got) != boots || got[boots-1] != r.phase {
		t.Fatal("wrong guests", got, r.fault())
	}
	if got := len(r.logged(fakePairReads)); r.copies(t) != 1 || got != reads {
		t.Fatal("wrong state of the live guest", r.copies(t), got, reads)
	}
}

// checkEnded requires that this many guests ended with their whole series. Every
// read had a challenge of its own, and no launcher and no copy is left.
func (r *pairReopening) checkEnded(t *testing.T, boots int) {
	t.Helper()
	r.checkBoots(t, boots)
	reads := r.logged(fakePairReads)
	if len(reads) != boots*2*relay.ProjectReads {
		t.Fatal("a guest ended without its whole series", len(reads), boots)
	}
	var projects [2]int
	seen := map[string]bool{}
	for _, read := range reads {
		project, token, _ := strings.Cut(read, ":")
		if len(token) != 32 || seen[token] || project != "0" && project != "1" {
			t.Fatal("wrong or repeated challenge", len(token), project)
		}
		seen[token] = true
		projects[project[0]-'0']++
	}
	if projects[0] != projects[1] {
		t.Fatal("read one project more often than the other", projects)
	}
	r.checkGone(t, boots)
}

func (r *pairReopening) checkGone(t *testing.T, boots int) {
	t.Helper()
	pids := r.logged(fakePairPIDs)
	if len(pids) != boots {
		t.Fatal("wrong number of launchers", len(pids), boots)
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

// awaitEnd returns once the idle guest and its copy are gone. The owner must
// still wait for visits then. It sends nothing, because a request could start a
// boot.
func (r *pairReopening) awaitEnd(t *testing.T) {
	t.Helper()
	limit := time.After(20 * time.Second)
	for r.copies(t) != 0 {
		select {
		case <-r.done:
			t.Fatal("the session ended with its idle guest", r.err, r.fault())
		case <-limit:
			t.Fatal("the idle guest did not end")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// Two visits share a guest, in any order of the URLs. After it has ended, the
// same URLs start another one on a new copy.
func TestPairWarm(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	for _, tc := range []struct {
		name  string
		order [3]int
	}{
		{"plain", [3]int{1, 1, 0}},
		{"idle", [3]int{0, 1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPairWarm(t, bundle, kernel, tc.name == "idle", len(tc.order))
			r.lease = 3 * time.Second
			before := r.evidence(t)
			// The host may sleep without a guest, but not beside one.
			var sleeps atomic.Int32
			r.power = func() (powerState, error) {
				return powerState{"sleep", fmt.Sprint(sleeps.Load())}, nil
			}
			r.start(t)
			urls := r.published(t)
			refused := func() {
				t.Helper()
				refuseCrossed(t, urls)
				for _, url := range urls {
					prefetch := strings.TrimSuffix(url.request(), "\r\n") + "Sec-Purpose: prefetch\r\n\r\n"
					url.expect(t, prefetch, demandMissing)
				}
			}
			visit := func(turn int) {
				t.Helper()
				url := urls[tc.order[turn]]
				url.expect(t, url.request(), pairVerifiedReply)
			}
			refused()
			r.checkBoots(t, 0)
			visit(0)
			r.checkLive(t, 1, 1)
			if _, err := openPairSource(t.Context(), r.prepared); !errors.Is(err, syscall.EWOULDBLOCK) {
				t.Fatal("expected a locked source", err)
			}
			visit(1)
			r.checkLive(t, 1, 2)
			r.awaitEnd(t)
			r.checkEnded(t, 1)
			sleeps.Add(1)
			refused()
			r.checkEnded(t, 1)
			visit(2)
			if err := r.wait(t); err != nil {
				t.Fatal(err, r.fault())
			}
			r.checkEnded(t, 2)
			r.unchanged(t, before)
			// The next owner can use the same pair in the earlier form.
			r.turns, r.stay = 0, false
			r.verified(t)
			r.unchanged(t, before)
		})
	}
}

// Visits cannot keep a guest until its launcher exits.
func TestPairWarmOldGuest(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	r := newPairWarm(t, bundle, kernel, false, 2)
	r.life = time.Nanosecond
	before := r.evidence(t)
	r.start(t)
	for _, url := range r.published(t) {
		url.expect(t, url.request(), pairVerifiedReply)
	}
	if err := r.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	r.checkEnded(t, 2)
	r.unchanged(t, before)
}

// No refusal may reach a launcher, copy the disk or publish a URL.
func TestPairWarmRefusals(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	r := newPairWarm(t, bundle, kernel, false, 2)
	for _, visits := range []int{-1, 0, 5} {
		bad := *r
		bad.turns = visits
		if err := bad.refuse(t, "number"); err != errPairVisits {
			t.Fatal("expected a wrong number", visits, err)
		}
	}
	if err := ServePairWarm(t.Context(), r.inputs, bundle, kernel, 0, nil); err != errPairVisits {
		t.Fatal("expected a wrong number", err)
	}
	swapped := *r
	swapped.inputs[0], swapped.inputs[1] = r.inputs[1], r.inputs[0]
	swapped.refuse(t, "swapped")
	unused := *r
	unused.inputs = newPairInputs(t)
	unused.refuse(t, "unused")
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

// A verified reply that a client already has never turns a later failure of the
// same guest into a success.
func TestPairWarmGuestFailures(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	for _, tc := range []struct {
		name, fault string
		visits      int   // asked for by the caller
		verified    int   // replies before the fault
		next        bool  // one more visit, which must fail
		want        error // any failure if nil
	}{
		{"first_value", fakePairCrossed, 2, 0, true, errPairReply},
		{"later_value", fakePairCrossed + "+3", 3, 1, true, errPairReply},
		{"later_challenge", fakePairStale + "+2", 3, 1, true, errPairReply},
		{"later_job", fakePairLostJob + "+2", 3, 1, true, errPairJobs},
		{"later_reply", fakePairLostReply + "+2", 3, 1, true, nil},
		{"spare_read", fakePairCrossed + "+7", 2, 2, false, errPairReply},
		{"unclean_end", fakePairUnclean, 2, 2, false, nil},
		{"unwritten_copy", fakePairUnwritten, 2, 2, false, recovery.ErrInvalid},
		{"replaced_copy", fakePairReplaced, 2, 2, false, recovery.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fault, count, counted := strings.Cut(tc.fault, "+")
			fault += "@" + probe.PairWarmIdle
			if counted {
				fault += "+" + count
			}
			setPairFault(t, kernel, fault)
			r := newPairWarm(t, bundle, kernel, true, tc.visits)
			before := r.evidence(t)
			r.start(t)
			urls := r.published(t)
			for turn := range tc.verified {
				url := urls[turn%2]
				url.expect(t, url.request(), pairVerifiedReply)
			}
			if tc.next {
				url := urls[tc.verified%2]
				url.expect(t, url.request(), demandFailed)
			}
			if err := r.wait(t); err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a failed session", err, r.fault())
			}
			r.checkBoots(t, 1)
			r.checkGone(t, 1)
			r.unchanged(t, before)
		})
	}
	setPairFault(t, kernel, "")
	// The launcher dies between two visits. The owner must not wait for the next.
	t.Run("lost_guest", func(t *testing.T) {
		r := newPairWarm(t, bundle, kernel, false, 3)
		before := r.evidence(t)
		r.start(t)
		urls := r.published(t)
		urls[1].expect(t, urls[1].request(), pairVerifiedReply)
		pids := r.logged(fakePairPIDs)
		if len(pids) != 1 {
			t.Fatal("expected one launcher", len(pids))
		}
		pid, err := strconv.Atoi(pids[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		if err := r.wait(t); !errors.Is(err, errPairGuest) {
			t.Fatal("expected a lost guest", err)
		}
		r.checkBoots(t, 1)
		r.checkGone(t, 1)
		r.unchanged(t, before)
	})
}

// Everything on the host can also end a session beside a live guest.
func TestPairWarmInterrupted(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	// first makes one visit and leaves its guest waiting for another one.
	first := func(t *testing.T, r *pairReopening) [2]*statusServer {
		t.Helper()
		r.start(t)
		urls := r.published(t)
		urls[1].expect(t, urls[1].request(), pairVerifiedReply)
		r.checkLive(t, 1, 1)
		return urls
	}
	t.Run("canceled", func(t *testing.T) {
		r := newPairWarm(t, bundle, kernel, false, 3)
		before := r.evidence(t)
		first(t, r)
		began := time.Now()
		r.cancel()
		if err := r.wait(t); !errors.Is(err, context.Canceled) {
			t.Fatal("expected a cancellation", err)
		}
		if elapsed := time.Since(began); elapsed > 5*time.Second {
			t.Fatal("the guest outlived the cancellation", elapsed)
		}
		r.checkBoots(t, 1)
		r.checkGone(t, 1)
		r.unchanged(t, before)
	})
	t.Run("expired_visits", func(t *testing.T) {
		r := newPairWarm(t, bundle, kernel, false, 3)
		r.visits = 6 * time.Second
		before := r.evidence(t)
		first(t, r)
		if err := r.wait(t); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("expected the end of the time for visits", err)
		}
		r.checkBoots(t, 1)
		r.checkGone(t, 1)
		r.unchanged(t, before)
	})
	t.Run("suspended", func(t *testing.T) {
		r := newPairWarm(t, bundle, kernel, false, 3)
		var slept atomic.Bool
		r.power = func() (powerState, error) {
			state, err := steadyPower()
			if slept.Load() {
				state.wake = "later"
			}
			return state, err
		}
		before := r.evidence(t)
		urls := first(t, r)
		slept.Store(true)
		urls[0].expect(t, urls[0].request(), demandFailed)
		if err := r.wait(t); err == nil {
			t.Fatal("kept a guest over a host sleep")
		}
		r.checkBoots(t, 1)
		r.checkGone(t, 1)
		r.unchanged(t, before)
	})
	t.Run("lost_port", func(t *testing.T) {
		r := newPairWarm(t, bundle, kernel, false, 3)
		reserve, lost := r.reserve, make(chan struct{})
		r.reserve = func(service forward.Service, port int) (pairPort, error) {
			p, err := reserve(service, port)
			if err != nil || service != r.prepared.service(0) {
				return p, err
			}
			return pairLostPort{p, lost}, nil
		}
		before := r.evidence(t)
		lose := sync.OnceFunc(func() { close(lost) })
		defer lose() // the session waits for this listener
		first(t, r)
		lose()
		if err := r.wait(t); !errors.Is(err, net.ErrClosed) {
			t.Fatal("expected a lost port", err)
		}
		r.checkBoots(t, 1)
		r.checkGone(t, 1)
		r.unchanged(t, before)
	})

	// The live guest still has the right values, but the source is another one.
	for name, change := range map[string]func(r *pairReopening, aside string) error{
		"replaced_disk": func(r *pairReopening, aside string) error {
			return swapFile(filepath.Join(r.journal, pairDiskFile), aside)
		},
		"changed_checkout": func(r *pairReopening, _ string) error {
			return os.WriteFile(filepath.Join(r.inputs[0].Root, "compose.yaml"), []byte("services: {}\n"), 0600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPairWarm(t, bundle, kernel, false, 3)
			urls := first(t, r)
			if err := change(r, filepath.Join(physicalTemp(t), "aside")); err != nil {
				t.Fatal(err)
			}
			after := r.evidence(t)
			urls[1].expect(t, urls[1].request(), demandFailed)
			if err := r.wait(t); err == nil {
				t.Fatal("verified a changed pair")
			}
			r.checkBoots(t, 1)
			r.checkGone(t, 1)
			r.unchanged(t, after)
		})
	}
}
