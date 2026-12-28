//go:build enginevm

package apple

import (
	"context"
	"errors"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

const (
	// pairQuiet is how long the first project goes without a visit before it
	// sleeps. The gate counts it from the end of the last visit.
	pairQuiet = 500 * time.Millisecond

	// pairPoll is the pause between two checks of the gate or of the guest.
	pairPoll = 10 * time.Millisecond

	// pairRetireLimit covers the end of one job and its acknowledgment.
	pairRetireLimit = 2 * time.Second

	// pairWakeLimit starts with the reservation of the new generation. The
	// guest must report both jobs before it ends.
	pairWakeLimit = 3 * time.Second
)

// pairIdleGuest is the authenticated guest of the idle boot. Only the first
// project can retire, advance and wake.
type pairIdleGuest interface {
	// jobs requires exactly this number of running jobs.
	jobs(ctx context.Context, running uint32) error

	// read verifies the saved value of one project at its current generation.
	read(ctx context.Context, i int) error

	// retire ends the job of the first project for a sleep or a stop.
	retire(ctx context.Context, action string) error

	// advance replaces the drained route with the next generation.
	advance() error

	// wake starts the job of the first project at that generation.
	wake(ctx context.Context) error
}

// pairIdleServer admits one visit to each of three private URLs. The first and
// the third one belong to the first project, which sleeps in between. The
// second project keeps its job, its route and its generation to the end.
//
// Only serve and its caller use the records. The gate also has a timer, but
// that one writes only to the store.
type pairIdleServer struct {
	pairServer
	store   *recovery.Store
	records *[2]recovery.Record
	quiet   time.Duration
	startup time.Duration
}

// serve takes over two Starting records and a guest that has both jobs ready.
// It returns nil only after a verified reply to every visit, with both records
// stopped and only the second job left in the guest. It never repeats a sleep,
// a wake or a read.
func (s *pairIdleServer) serve(ctx context.Context, guest pairIdleGuest) (result error) {
	offers := [3]*statusOffer{s.offer(0), s.offer(1), s.offer(0)}
	var gate *wake.Gate
	defer func() {
		// Retire the gate in every case, so that its timer cannot write later.
		// If this stop is not saved, the caller tries once more.
		if gate != nil && gate.Stop() == nil {
			s.records[0].Phase = recovery.Stopped
		}
		if result == nil {
			return
		}
		// A visit may already wait for its turn. Nobody else will answer it.
		for _, offer := range offers {
			if visit := offer.retire(); visit != nil {
				_ = s.answer(ctx, *visit, result)
			}
		}
	}()

	// The caller has authenticated the guest and has seen both jobs.
	first, err := wake.PublishStart(s.store, s.records[0])
	if err != nil {
		return err
	}
	gate = first
	s.records[0].Phase = recovery.Ready
	if err := s.save(1, recovery.Ready); err != nil {
		return err
	}
	for i := range s.ports {
		if err := s.ports[i].Activate(s.routes[i], offers[i].serve); err != nil {
			return err
		}
	}
	if err := s.publish(ctx, offers[:]...); err != nil {
		return err
	}

	// The first reply opens the second URL. A visit that comes at once waits in
	// its offer until the first project sleeps.
	visit, err := awaitPairVisit(ctx, offers[0])
	if err != nil {
		return err
	}
	if err := s.dispatch(ctx, gate, guest, visit, offers[1]); err != nil {
		return err
	}
	if err := s.sleep(ctx, gate, guest); err != nil {
		return err
	}
	next, err := wake.Open(s.store, s.records[0].Key, s.startup)
	if err != nil {
		return err
	}
	gate = next
	// The old generation is drained. The new URL is on the port from here on,
	// but it stays busy until the second value is verified.
	if err := guest.advance(); err != nil {
		return err
	}
	s.routes[0].Generation++
	if err := s.ports[0].Activate(s.routes[0], offers[2].serve); err != nil {
		return err
	}

	visit, err = awaitPairVisit(ctx, offers[1])
	if err != nil {
		return err
	}
	if err := s.reply(ctx, visit, s.check(ctx, guest, 1, 1), offers[2]); err != nil {
		return err
	}

	// Only this admission may reserve a launch.
	visit, err = awaitPairVisit(ctx, offers[2])
	if err != nil {
		return err
	}
	if err := s.wake(ctx, gate, guest); err != nil {
		return s.answer(ctx, visit, err)
	}
	if err := s.dispatch(ctx, gate, guest, visit, nil); err != nil {
		return err
	}
	return s.stop(ctx, gate, guest)
}

// awaitPairVisit takes the visit of one URL from its handler.
func awaitPairVisit(ctx context.Context, offer *statusOffer) (statusVisit, error) {
	select {
	case <-ctx.Done():
		return statusVisit{}, ctx.Err()
	case visit := <-offer.admitted:
		return visit, nil
	}
}

// save keeps the old record if the store refuses the update.
func (s *pairIdleServer) save(i int, phase recovery.Phase) error {
	saved, err := s.store.Update(s.records[i], phase)
	if err != nil {
		return err
	}
	s.records[i] = saved
	return nil
}

// check verifies one value while the guest has exactly this number of jobs.
func (s *pairIdleServer) check(ctx context.Context, guest pairIdleGuest, i int, running uint32) error {
	return s.verify(ctx, i, func(ctx context.Context, i int) error {
		if err := guest.jobs(ctx, running); err != nil {
			return err
		}
		if err := guest.read(ctx, i); err != nil {
			return err
		}
		return guest.jobs(ctx, running)
	})
}

// reply opens the next URL after a verified value, before the client can see
// its reply.
func (s *pairIdleServer) reply(ctx context.Context, visit statusVisit, failure error, next *statusOffer) error {
	if failure == nil && next != nil {
		next.busy.Store(false)
	}
	return s.answer(ctx, visit, failure)
}

// dispatch answers one visit to the first project as an operation of its gate.
// The project cannot sleep before the end of the reply, and the quiet time
// starts there.
func (s *pairIdleServer) dispatch(ctx context.Context, gate *wake.Gate, guest pairIdleGuest, visit statusVisit, next *statusOffer) error {
	answered := false
	err := gate.Dispatch(ctx, func(ctx context.Context, r recovery.Record) error {
		answered = true
		err := recovery.ErrStale
		if r == s.records[0] {
			err = s.check(ctx, guest, 0, 2)
		}
		return s.reply(ctx, visit, err, next)
	})
	if !answered {
		return s.answer(ctx, visit, err)
	}
	return err
}

// sleep waits for the quiet time and ends the first job. The gate saves the
// sleep first, so an interruption can never look like a running project.
func (s *pairIdleServer) sleep(ctx context.Context, gate *wake.Gate, guest pairIdleGuest) error {
	for {
		slept, err := gate.SleepIfIdle(s.quiet)
		if err != nil {
			return err
		}
		if slept {
			break
		}
		if err := pausePair(ctx); err != nil {
			return err
		}
	}
	s.records[0].Phase = recovery.Sleeping
	if err := s.current(); err != nil {
		return err
	}
	return s.retire(ctx, guest, "sleep")
}

// retire closes admission before it ends the job, and it requires the second
// project to run alone afterwards.
func (s *pairIdleServer) retire(ctx context.Context, guest pairIdleGuest, action string) error {
	if err := s.ports[0].Retire(ctx, s.routes[0]); err != nil {
		return err
	}
	if err := guest.retire(ctx, action); err != nil {
		return err
	}
	return guest.jobs(ctx, 1)
}

// wake reserves the next generation once and starts its job. It checks the
// host and the lone second job first, because a reservation is final.
func (s *pairIdleServer) wake(ctx context.Context, gate *wake.Gate, guest pairIdleGuest) error {
	if err := s.current(); err != nil {
		return err
	}
	if err := guest.jobs(ctx, 1); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, s.startup)
	defer cancel()
	starting, first, err := gate.Join(ctx)
	if err != nil {
		return err
	}
	want := s.records[0]
	want.Generation++
	want.Phase = recovery.Starting
	if !first || starting != want || starting.Generation != s.routes[0].Generation {
		return recovery.ErrStale
	}
	s.records[0] = starting
	if err := guest.wake(ctx); err != nil {
		return err
	}
	if err := guest.jobs(ctx, 2); err != nil {
		return err
	}
	if err := gate.Ready(starting); err != nil {
		return err
	}
	s.records[0].Phase = recovery.Ready
	return nil
}

// stop ends the first project and then closes the second one. The job of the
// second project is left for the shutdown of the guest.
func (s *pairIdleServer) stop(ctx context.Context, gate *wake.Gate, guest pairIdleGuest) error {
	if err := gate.Stop(); err != nil {
		return err
	}
	s.records[0].Phase = recovery.Stopped
	if err := s.retire(ctx, guest, "stop"); err != nil {
		return err
	}
	if err := s.current(); err != nil {
		return err
	}
	if err := s.ports[1].Retire(ctx, s.routes[1]); err != nil {
		return err
	}
	if err := s.save(1, recovery.Stopped); err != nil {
		return err
	}
	return ctx.Err()
}

// pausePair waits for one poll.
func pausePair(ctx context.Context) error {
	timer := time.NewTimer(pairPoll)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// pairSession is the real guest of an idle boot. Its own copy of the launch
// has the current generation of the first project.
type pairSession struct {
	launch pairLaunch
	boot   *session.Boot
	link   *relay.Projects
	client *control.Client
}

func (g *pairSession) jobs(ctx context.Context, running uint32) error {
	return pairJobs(ctx, g.client, running)
}

func (g *pairSession) read(ctx context.Context, i int) error {
	return g.launch.read(ctx, g.boot, g.link, i)
}

func (g *pairSession) wake(ctx context.Context) error { return g.transition(ctx, "wake") }

// advance fails while any operation still uses the old route. The operation of
// the whole boot uses the other project for this reason.
func (g *pairSession) advance() error {
	old := g.launch.owners.Route(0)
	next := old
	next.Generation++
	if err := g.boot.Advance(old, next); err != nil {
		return err
	}
	g.launch.owners[0].Generation = next.Generation
	return nil
}

// transition uses one relay turn of the first project. The guest repeats the
// action when it is done.
func (g *pairSession) transition(ctx context.Context, action string) error {
	route := g.launch.owners.Route(0)
	return g.boot.Run(ctx, route, func(call context.Context) error {
		reply, err := g.link.Call(call, route, []byte(action))
		if err != nil {
			return err
		}
		if string(reply) != action {
			return errPairReply
		}
		return call.Err()
	})
}

// retire asks for the end of the first job and reads the status meanwhile. The
// guest acknowledges only after a status that shows the second job alone, so
// waiting for the reply first would never end. The request has returned in
// every case before retire does.
func (g *pairSession) retire(ctx context.Context, action string) error {
	ctx, cancel := context.WithTimeout(ctx, pairRetireLimit)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- g.transition(ctx, action) }()
	fail := func(err error) error {
		cancel()
		return errors.Join(err, <-done)
	}
	for {
		running, err := pairRunning(ctx, g.client)
		if err != nil {
			return fail(err)
		}
		switch running {
		case 1:
			return <-done
		case 2: // the job has not ended yet
		default:
			return fail(errPairJobs)
		}
		select {
		case err := <-done:
			// The guest answered without that status, or the request failed.
			return errors.Join(errPairJobs, err)
		default:
		}
		if err := pausePair(ctx); err != nil {
			return fail(err)
		}
	}
}
