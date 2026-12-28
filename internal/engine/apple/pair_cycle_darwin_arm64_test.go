//go:build enginevm

package apple

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

var errIdleStep = errors.New("step")

// idleGuest takes the place of the guest behind pairIdleServer. It counts the
// jobs and records every step that would reach the real one.
type idleGuest struct {
	mu      sync.Mutex
	running uint32
	steps   []string
	fail    string // the step to fail, with the number of earlier ones like it
	stuck   string // the step that changes no job
	hang    string // the step that waits for the end of its context
}

// step returns whether the step may change the jobs.
func (g *idleGuest) step(ctx context.Context, name string) (bool, error) {
	g.mu.Lock()
	earlier := 0
	for _, step := range g.steps {
		if step == name {
			earlier++
		}
	}
	g.steps = append(g.steps, name)
	g.mu.Unlock()
	if name == g.hang {
		<-ctx.Done()
		return false, ctx.Err()
	}
	if g.fail == fmt.Sprintf("%s after %d", name, earlier) {
		return false, errIdleStep
	}
	return name != g.stuck, ctx.Err()
}

func (g *idleGuest) set(running uint32) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.running = running
}

func (g *idleGuest) seen() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return strings.Join(g.steps, ", ")
}

func (g *idleGuest) jobs(ctx context.Context, running uint32) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.running != running {
		return errPairJobs
	}
	return ctx.Err()
}

func (g *idleGuest) read(ctx context.Context, i int) error {
	_, err := g.step(ctx, fmt.Sprint("read ", i))
	return err
}

func (g *idleGuest) retire(ctx context.Context, action string) error {
	changed, err := g.step(ctx, action)
	if changed {
		g.set(1)
	}
	return err
}

func (g *idleGuest) advance() error {
	_, err := g.step(context.Background(), "advance")
	return err
}

func (g *idleGuest) wake(ctx context.Context) error {
	changed, err := g.step(ctx, "wake")
	if changed {
		g.set(2)
	}
	return err
}

// The steps of a whole session, up to the end of each visit.
const (
	idleFirstSteps  = "read 0"
	idleSleepSteps  = idleFirstSteps + ", sleep, advance"
	idleSecondSteps = idleSleepSteps + ", read 1"
	idleThirdSteps  = idleSecondSteps + ", wake, read 0"
	idleAllSteps    = idleThirdSteps + ", stop"
)

// idleSite is one published idle server on two real ports with a real journal.
type idleSite struct {
	pairIdleServer
	guest   *idleGuest
	keys    [2]recovery.Key
	urls    [3]*statusServer
	changed atomic.Bool // the preparations no longer match
	sink    demandSink
	cancel  context.CancelFunc
	done    chan struct{}
	err     error
}

func newIdleSite(t *testing.T) *idleSite {
	t.Helper()
	base := newPairSite(t)
	dir := filepath.Join(physicalTemp(t), "journal")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := recovery.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	s := &idleSite{guest: &idleGuest{running: 2}, sink: base.sink, done: make(chan struct{})}
	var records [2]recovery.Record
	for i := range records {
		s.keys[i] = recovery.Key{Project: base.routes[i].Project, Volume: uint32(i + 1)}
		record, err := store.Create(s.keys[i])
		// The two earlier boots of the trial used generations 2 and 3.
		for _, phase := range []recovery.Phase{
			recovery.Starting, recovery.Stopped, recovery.Starting, recovery.Stopped, recovery.Starting,
		} {
			if err != nil {
				t.Fatal(err)
			}
			record, err = store.Update(record, phase)
		}
		if err != nil || record.Generation != base.routes[i].Generation {
			t.Fatal("cannot reserve the idle boot", record.Generation, err)
		}
		records[i] = record
	}
	s.pairIdleServer = pairIdleServer{
		pairServer: base.pairServer, store: store, records: &records,
		quiet: 50 * time.Millisecond, startup: 10 * time.Second,
	}
	s.current = func() error {
		if s.changed.Load() {
			return composeplan.ErrIdentity
		}
		for i, key := range s.keys {
			if saved, err := store.Load(key); err != nil || saved != records[i] {
				return errors.Join(recovery.ErrStale, err)
			}
		}
		return nil
	}
	return s
}

func (s *idleSite) start(t *testing.T, limit time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	s.cancel = cancel
	go func() {
		defer close(s.done)
		s.err = s.serve(ctx, s.guest)
	}()
	// Join the owner before the ports and the journal go away.
	t.Cleanup(func() {
		cancel()
		<-s.done
	})
	select {
	case <-s.done:
		t.Fatal("no publication", s.err)
	case lines := <-s.sink:
		s.urls = splitIdleURLs(t, lines, [2]string{s.ports[0].Address(), s.ports[1].Address()})
	}
}

func (s *idleSite) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(20 * time.Second):
		t.Fatal("the idle server did not return")
	}
	if len(s.sink) != 0 {
		t.Fatal("published more than once")
	}
	return s.err
}

// saved requires both records in the store. Only the first project may leave
// its generation.
func (s *idleSite) saved(t *testing.T, generation uint64, first, second recovery.Phase) {
	t.Helper()
	for i, want := range []recovery.Record{
		{Key: s.keys[0], Generation: generation, Phase: first},
		{Key: s.keys[1], Generation: 4, Phase: second},
	} {
		if got, err := s.store.Load(want.Key); err != nil || got != want {
			t.Fatal("wrong saved record", i, got.Generation, got.Phase, err)
		}
	}
}

func (s *idleSite) reached(t *testing.T, want string) {
	t.Helper()
	if got := s.guest.seen(); got != want {
		t.Fatalf("the guest saw %q, want %q", got, want)
	}
}

// splitIdleURLs requires one line for each project and another one for the
// first project, all with different paths.
func splitIdleURLs(t *testing.T, lines string, hosts [2]string) (urls [3]*statusServer) {
	t.Helper()
	parts := strings.SplitAfter(lines, "\n")
	if len(parts) != 4 || parts[3] != "" {
		t.Fatal("expected three URL lines", len(parts))
	}
	early := splitPairURLs(t, parts[0]+parts[1], hosts)
	late := splitPairURLs(t, parts[1]+parts[2], [2]string{hosts[1], hosts[0]})
	if early[0].target == late[1].target {
		t.Fatal("one private path for both visits of the first project")
	}
	return [3]*statusServer{early[0], early[1], late[1]}
}

// refuseIdleReplay sends a used URL while its route may be changing. The port
// can also close the connection then. No reply may confirm a value.
func refuseIdleReplay(t *testing.T, url *statusServer) {
	t.Helper()
	switch got, _ := exchange(url.host, url.request()); got {
	case "", demandBusy, demandMissing:
	default:
		t.Fatal("answered a used URL", len(got))
	}
}

func TestPairIdleServe(t *testing.T) {
	s := newIdleSite(t)
	s.quiet = 300 * time.Millisecond
	s.start(t, time.Minute)
	first, second, third := s.urls[0], s.urls[1], s.urls[2]
	s.saved(t, 4, recovery.Ready, recovery.Ready)
	refuseCrossed(t, [2]*statusServer{first, second})
	// The third URL belongs to a generation that does not exist yet.
	third.expect(t, third.request(), demandMissing)
	second.expect(t, second.request(), demandBusy)
	s.reached(t, "")

	began := time.Now()
	first.expect(t, first.request(), pairVerifiedReply)
	refuseIdleReplay(t, first)
	// This visit comes long before the sleep and waits for it.
	second.expect(t, second.request(), pairVerifiedReply)
	if time.Since(began) < s.quiet {
		t.Fatal("the first project slept without its quiet time")
	}
	s.reached(t, idleSecondSteps)
	s.saved(t, 4, recovery.Sleeping, recovery.Ready)

	// Only the exact GET may wake the first project.
	for range 2 {
		first.expect(t, first.request(), demandMissing)
		second.expect(t, second.request(), demandBusy)
	}
	refuseCrossed(t, [2]*statusServer{third, second})
	for _, request := range []string{
		"HEAD " + third.target + " HTTP/1.1\r\nHost: " + third.host + "\r\n\r\n",
		"GET " + third.target + "?a=1 HTTP/1.1\r\nHost: " + third.host + "\r\n\r\n",
		"GET " + third.target + " HTTP/1.1\r\nHost: " + third.host + "\r\nSec-Purpose: prefetch\r\n\r\n",
		third.request() + "x",
	} {
		third.expect(t, request, demandMissing)
	}
	s.reached(t, idleSecondSteps)
	s.saved(t, 4, recovery.Sleeping, recovery.Ready)

	third.expect(t, third.request(), pairVerifiedReply)
	if err := s.wait(t); err != nil {
		t.Fatal(err)
	}
	s.reached(t, idleAllSteps)
	s.saved(t, 5, recovery.Stopped, recovery.Stopped)
	for _, url := range s.urls {
		refuseIdleReplay(t, url)
	}
	s.reached(t, idleAllSteps)
}

// The second URL refuses a visit until the first value is verified, and the
// third one does so until the second value is.
func TestPairIdleServeEarly(t *testing.T) {
	s := newIdleSite(t)
	s.start(t, time.Minute)
	s.urls[0].expect(t, s.urls[0].request(), pairVerifiedReply)
	limit := time.After(10 * time.Second)
	for s.guest.seen() != idleSleepSteps {
		select {
		case <-limit:
			t.Fatal("the first project did not sleep")
		case <-time.After(pairPoll):
		}
	}
	// The old route is gone. The new one follows at once, but stays busy.
	for {
		got, _ := exchange(s.urls[2].host, s.urls[2].request())
		if got == demandBusy {
			break
		}
		if got != "" {
			t.Fatal("unexpected reply before the second visit", len(got))
		}
		select {
		case <-limit:
			t.Fatal("the third URL did not open")
		case <-time.After(pairPoll):
		}
	}
	s.reached(t, idleSleepSteps)
	s.saved(t, 4, recovery.Sleeping, recovery.Ready)
	for _, url := range s.urls[1:] {
		url.expect(t, url.request(), pairVerifiedReply)
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err)
	}
	s.reached(t, idleAllSteps)
}

// Many requests at once still wake the project only once.
func TestPairIdleServeReplay(t *testing.T) {
	s := newIdleSite(t)
	s.start(t, time.Minute)
	for _, url := range s.urls {
		const callers = 8
		start, replies := make(chan struct{}), make(chan string, callers)
		for range callers {
			go func() {
				<-start
				// The port closes late connections once the visit is over.
				reply, _ := exchange(url.host, url.request())
				replies <- reply
			}()
		}
		close(start)
		won := 0
		for range callers {
			switch got := <-replies; got {
			case pairVerifiedReply:
				won++
			case "", demandBusy, demandMissing:
			default:
				t.Error("unexpected reply", len(got))
			}
		}
		if won != 1 {
			t.Fatal("expected one winner", won)
		}
	}
	if err := s.wait(t); err != nil {
		t.Fatal(err)
	}
	s.reached(t, idleAllSteps)
	s.saved(t, 5, recovery.Stopped, recovery.Stopped)
}

// Every failure ends the session at its visit. The later URLs confirm nothing,
// and the first project is stopped at its last generation.
func TestPairIdleServeFailures(t *testing.T) {
	for _, tc := range []struct {
		name       string
		setup      func(*idleSite)
		verified   int  // replies before the failure
		failed     bool // the next visit gets the failure as its reply
		steps      string
		generation uint64
		want       error
	}{
		{"first_read", func(s *idleSite) { s.guest.fail = "read 0 after 0" }, 0, true, idleFirstSteps, 4, errIdleStep},
		{"failed_sleep", func(s *idleSite) { s.guest.fail = "sleep after 0" }, 1, false, idleFirstSteps + ", sleep", 4, errIdleStep},
		{"job_after_sleep", func(s *idleSite) { s.guest.stuck = "sleep" }, 1, false, idleFirstSteps + ", sleep", 4, errPairJobs},
		{"failed_advance", func(s *idleSite) { s.guest.fail = "advance after 0" }, 1, false, idleSleepSteps, 4, errIdleStep},
		{"second_read", func(s *idleSite) { s.guest.fail = "read 1 after 0" }, 1, true, idleSecondSteps, 4, errIdleStep},
		{"failed_wake", func(s *idleSite) { s.guest.fail = "wake after 0" }, 2, true, idleSecondSteps + ", wake", 5, errIdleStep},
		{"no_job_after_wake", func(s *idleSite) { s.guest.stuck = "wake" }, 2, true, idleSecondSteps + ", wake", 5, errPairJobs},
		{"slow_wake", func(s *idleSite) {
			s.guest.hang, s.startup = "wake", 200*time.Millisecond
		}, 2, true, idleSecondSteps + ", wake", 5, context.DeadlineExceeded},
		{"changed_value", func(s *idleSite) { s.guest.fail = "read 0 after 1" }, 2, true, idleThirdSteps, 5, errIdleStep},
		{"failed_stop", func(s *idleSite) { s.guest.fail = "stop after 0" }, 3, false, idleAllSteps, 5, errIdleStep},
		{"job_after_stop", func(s *idleSite) { s.guest.stuck = "stop" }, 3, false, idleAllSteps, 5, errPairJobs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdleSite(t)
			tc.setup(s)
			s.start(t, time.Minute)
			for _, url := range s.urls[:tc.verified] {
				url.expect(t, url.request(), pairVerifiedReply)
			}
			if tc.failed {
				next := s.urls[tc.verified]
				next.expect(t, next.request(), demandFailed)
			}
			if err := s.wait(t); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			for _, url := range s.urls {
				refuseIdleReplay(t, url)
			}
			s.reached(t, tc.steps)
			// The caller stops the second project once the launcher has exited.
			s.saved(t, tc.generation, recovery.Stopped, recovery.Ready)
			if s.records[0].Phase != recovery.Stopped || s.records[0].Generation != tc.generation {
				t.Fatal("the caller got another record", s.records[0].Generation, s.records[0].Phase)
			}
		})
	}

	// A visit that already waits gets the failure too.
	t.Run("waiting_visit", func(t *testing.T) {
		s := newIdleSite(t)
		s.quiet, s.guest.fail = time.Second, "sleep after 0"
		s.start(t, time.Minute)
		s.urls[0].expect(t, s.urls[0].request(), pairVerifiedReply)
		s.urls[1].expect(t, s.urls[1].request(), demandFailed)
		if err := s.wait(t); !errors.Is(err, errIdleStep) {
			t.Fatal("expected a failed sleep", err)
		}
	})
}

// While the first project sleeps, a change on the host or the end of the
// session must leave it asleep.
func TestPairIdleServeAsleep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		change  func(t *testing.T, s *idleSite)
		visited bool // the third visit still gets a failed reply
		want    error
	}{
		{"changed", func(_ *testing.T, s *idleSite) { s.changed.Store(true) }, true, composeplan.ErrIdentity},
		{"lost_peer", func(_ *testing.T, s *idleSite) { s.guest.set(0) }, true, errPairJobs},
		{"stopped", func(t *testing.T, s *idleSite) {
			asleep := recovery.Record{Key: s.keys[0], Generation: 4, Phase: recovery.Sleeping}
			if _, err := s.store.Update(asleep, recovery.Stopped); err != nil {
				t.Fatal(err)
			}
		}, true, recovery.ErrStale},
		{"canceled", func(_ *testing.T, s *idleSite) { s.cancel() }, false, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdleSite(t)
			s.start(t, time.Minute)
			for _, url := range s.urls[:2] {
				url.expect(t, url.request(), pairVerifiedReply)
			}
			tc.change(t, s)
			if tc.visited {
				s.urls[2].expect(t, s.urls[2].request(), demandFailed)
			}
			if err := s.wait(t); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			s.reached(t, idleSecondSteps)
			s.saved(t, 4, recovery.Stopped, recovery.Ready)
		})
	}
}

// The session can also end before the sleep. A waiting visit is then released
// without a verified reply.
func TestPairIdleServeCanceled(t *testing.T) {
	t.Run("before_a_visit", func(t *testing.T) {
		s := newIdleSite(t)
		s.start(t, time.Minute)
		s.cancel()
		if err := s.wait(t); !errors.Is(err, context.Canceled) {
			t.Fatal("expected a cancellation", err)
		}
		s.reached(t, "")
		s.saved(t, 4, recovery.Stopped, recovery.Ready)
	})
	t.Run("before_the_sleep", func(t *testing.T) {
		s := newIdleSite(t)
		s.quiet = time.Minute
		s.start(t, time.Minute)
		s.urls[0].expect(t, s.urls[0].request(), pairVerifiedReply)
		reply := make(chan string, 1)
		go func() {
			got, _ := exchange(s.urls[1].host, s.urls[1].request())
			reply <- got
		}()
		select {
		case got := <-reply:
			t.Fatal("answered the second visit before the sleep", len(got))
		case <-time.After(300 * time.Millisecond):
		}
		s.cancel()
		if err := s.wait(t); !errors.Is(err, context.Canceled) {
			t.Fatal("expected a cancellation", err)
		}
		if got := <-reply; got != "" {
			t.Fatal("replied after a cancellation", len(got))
		}
		s.reached(t, idleFirstSteps)
		s.saved(t, 4, recovery.Stopped, recovery.Ready)
	})
	t.Run("deadline", func(t *testing.T) {
		s := newIdleSite(t)
		s.quiet = time.Minute
		s.start(t, 2*time.Second)
		s.urls[0].expect(t, s.urls[0].request(), pairVerifiedReply)
		if err := s.wait(t); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("expected the end of the visits", err)
		}
		s.reached(t, idleFirstSteps)
		s.saved(t, 4, recovery.Stopped, recovery.Ready)
	})
}

// The new phase has one generation and one sleeping project. It must not
// change what the other phases accept.
func TestPairIdlePhase(t *testing.T) {
	if !probe.PairRoutes(probe.PairIdle) || probe.WakeTarget(probe.PairIdle) != 0 || probe.Withdrawn(probe.PairIdle) != -1 {
		t.Fatal("wrong profile of the idle boot")
	}
	accepts := func(phase string, first, second uint64) bool {
		owners := pairOwners(first)
		owners[1].Generation = second
		launch := pairLaunch{phase: phase, owners: owners}
		switch phase {
		case probe.PairIdle:
			launch.idle = func(context.Context, pairIdleGuest) error { return nil }
		case probe.PairHTTP:
			launch.serve = func(context.Context, func(context.Context, int) error) error { return nil }
		}
		_, err := launch.payload()
		return err == nil
	}
	for first := uint64(1); first <= 11; first++ {
		for second := uint64(1); second <= 11; second++ {
			want := first == 4 && second == 4
			if accepts(probe.PairIdle, first, second) != want || accepts(probe.PairHTTP, first, second) != want {
				t.Fatal("wrong generations for a third boot", first, second)
			}
			if accepts(probe.PairWakeMain, first, second) || accepts(probe.PairWakeTopic, first, second) {
				t.Fatal("a trial accepted a later boot", first, second)
			}
		}
	}
}

func newPairIdleRun(t *testing.T, bundle, kernel string) *pairRun {
	t.Helper()
	r := newPairRun(t, bundle, kernel)
	r.idle, r.quiet = true, 100*time.Millisecond
	return r
}

// publishedIdle waits for the three URLs of the last boot.
func (r *pairRun) publishedIdle(t *testing.T) [3]*statusServer {
	t.Helper()
	select {
	case <-r.done:
		t.Fatal("no publication", r.err, r.fault())
	case lines := <-r.sink:
		return splitIdleURLs(t, lines, [2]string{pairHost(r.prepared.port(0)), pairHost(r.prepared.port(1))})
	}
	return [3]*statusServer{}
}

// checkPairIdleReceipt requires the receipt of the idle trial and no other one.
func checkPairIdleReceipt(t *testing.T, p preparedPair) [2]string {
	t.Helper()
	journal := p.path(0, pairState)
	if _, err := os.Lstat(filepath.Join(journal, pairReceiptFile)); !os.IsNotExist(err) {
		t.Fatal("the idle trial left the receipt of the other trial")
	}
	data, err := trialFile(filepath.Join(journal, pairIdleReceiptFile), true)
	if err != nil {
		t.Fatal("missing idle receipt")
	}
	var got pairIdleReceipt
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal("invalid idle receipt")
	}
	if got.Generations != [2]uint64{5, 4} {
		t.Fatal("wrong generations in the idle receipt", got.Generations)
	}
	return comparePairReceipt(t, p, got.pairReceipt)
}

func TestPairIdleTrial(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	r := newPairIdleRun(t, bundle, kernel)
	checkouts := [2]string{treeOf(t, r.inputs[0].Root), treeOf(t, r.inputs[1].Root)}
	r.start(t)
	urls := r.publishedIdle(t)
	if got := pairBoots(t, r.journal); !slices.Equal(got, []string{"pair-create", "pair-resume", "pair-idle"}) {
		t.Fatal("published before the cold restart", got)
	}
	refuseCrossed(t, [2]*statusServer{urls[0], urls[1]})
	urls[1].expect(t, urls[1].request(), demandBusy)
	urls[0].expect(t, urls[0].request(), pairVerifiedReply)
	urls[1].expect(t, urls[1].request(), pairVerifiedReply)
	urls[0].expect(t, urls[0].request(), demandMissing)
	refuseCrossed(t, [2]*statusServer{urls[2], urls[1]})
	urls[2].expect(t, urls[2].request(), pairVerifiedReply)
	if err := r.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	// The wake used the guest of the third boot.
	if got := pairBoots(t, r.journal); len(got) != 3 {
		t.Fatal("wrong number of boots", got)
	}
	r.checkFree(t)
	checkPairRecords(t, r.prepared, 5, 4)
	for i, in := range r.inputs {
		if treeOf(t, in.Root) != checkouts[i] {
			t.Fatal("the trial changed a checkout", i)
		}
	}
	if r.prepared.current() != nil || !r.prepared.holds(pairState) {
		t.Fatal("the trial changed a preparation")
	}
	if checkPairIdleReceipt(t, r.prepared) != fakePairDigests(t, r.prepared) {
		t.Fatal("the receipt does not match the saved value of each project")
	}
	r.refuseAgain(t)
}

// A guest that breaks the idle protocol ends the trial without a receipt.
func TestPairIdleTrialGuestFailures(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	for _, tc := range []struct {
		name, fault string
		verified    int // replies before the failure, or -1 without URLs
		first       uint64
		want        error // any failure if nil
	}{
		{"one_job", fakePairOneJob, -1, 4, errPairJobs},
		{"lost_job", fakePairLostJob, 0, 4, errPairJobs},
		{"crossed_value", fakePairCrossed, 0, 4, errPairReply},
		{"stale_challenge", fakePairStale, 0, 4, errPairReply},
		{"job_after_sleep", fakePairAwake, 1, 4, errPairJobs},
		{"lost_in_wake", fakePairNoWake, 2, 5, nil},
		{"no_job_after_wake", fakePairAsleep, 2, 5, errPairJobs},
		{"value_after_wake", fakePairForgot, 2, 5, errPairReply},
		{"unclean_end", fakePairUnclean, 3, 5, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPairFault(t, kernel, tc.fault+"@pair-idle")
			r := newPairIdleRun(t, bundle, kernel)
			r.start(t)
			if tc.verified >= 0 {
				urls := r.publishedIdle(t)
				for _, url := range urls[:tc.verified] {
					url.expect(t, url.request(), pairVerifiedReply)
				}
				if tc.verified < len(urls) {
					// The owner can end before it admits or answers this visit.
					next := urls[tc.verified]
					if got, _ := exchange(next.host, next.request()); got == pairVerifiedReply {
						t.Fatal("confirmed a failed visit")
					}
				}
			}
			if err := r.wait(t); !errors.Is(err, ErrPairAttempt) || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a failed attempt", err, r.fault())
			}
			r.checkUnconfirmedAt(t, tc.first, 4)
		})
	}
}

// Everything on the host can also end the trial while the first project
// sleeps. None of it may wake the project.
func TestPairIdleTrialInterrupted(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	setPairFault(t, kernel, "")
	asleep := func(t *testing.T, r *pairRun) [3]*statusServer {
		t.Helper()
		r.start(t)
		urls := r.publishedIdle(t)
		for _, url := range urls[:2] {
			url.expect(t, url.request(), pairVerifiedReply)
		}
		return urls
	}
	failed := func(t *testing.T, r *pairRun, want error) {
		t.Helper()
		if err := r.wait(t); !errors.Is(err, ErrPairAttempt) || want != nil && !errors.Is(err, want) {
			t.Fatal("expected an interrupted attempt", err, r.fault())
		}
	}
	t.Run("canceled", func(t *testing.T) {
		r := newPairIdleRun(t, bundle, kernel)
		asleep(t, r)
		began := time.Now()
		r.cancel()
		failed(t, r, nil)
		if elapsed := time.Since(began); elapsed > 5*time.Second {
			t.Fatal("the launcher outlived the cancellation", elapsed)
		}
		r.checkUnconfirmed(t, 4)
	})
	t.Run("expired_visits", func(t *testing.T) {
		r := newPairIdleRun(t, bundle, kernel)
		r.visits = 6 * time.Second
		asleep(t, r)
		failed(t, r, context.DeadlineExceeded)
		r.checkUnconfirmed(t, 4)
	})
	t.Run("suspended", func(t *testing.T) {
		r := newPairIdleRun(t, bundle, kernel)
		var slept atomic.Bool
		r.power = func() (powerState, error) {
			if slept.Load() {
				return powerState{"later sleep", "later wake"}, nil
			}
			return steadyPower()
		}
		urls := asleep(t, r)
		slept.Store(true)
		if got, _ := exchange(urls[2].host, urls[2].request()); got == pairVerifiedReply {
			t.Fatal("confirmed a visit after a suspend")
		}
		failed(t, r, nil)
		r.checkUnconfirmed(t, 4)
	})
	t.Run("lost_port", func(t *testing.T) {
		r := newPairIdleRun(t, bundle, kernel)
		lost := make(chan struct{})
		r.reserve = func(service forward.Service, port int) (pairPort, error) {
			p, err := reservePairPort(service, port)
			if err != nil || service != r.prepared.service(1) {
				return p, err
			}
			return pairLostPort{p, lost}, nil
		}
		lose := sync.OnceFunc(func() { close(lost) })
		defer lose() // the trial waits for this listener
		asleep(t, r)
		lose()
		failed(t, r, net.ErrClosed)
		r.checkUnconfirmed(t, 4)
	})
	t.Run("changed_checkout", func(t *testing.T) {
		r := newPairIdleRun(t, bundle, kernel)
		urls := asleep(t, r)
		path := filepath.Join(r.inputs[1].Root, "compose.yaml")
		_, undo := keepFile(t, path)
		writePairFile(t, path, "services: {}\n")
		urls[2].expect(t, urls[2].request(), demandFailed)
		failed(t, r, nil)
		undo()
		r.checkUnconfirmed(t, 4)
	})
}
