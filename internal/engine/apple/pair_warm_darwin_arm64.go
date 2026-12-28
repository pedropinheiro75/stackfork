//go:build enginevm

package apple

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

const (
	// pairWarmIdle is how long a guest waits for another visit after the end of a
	// reply, also while that client keeps its connection open.
	pairWarmIdle = time.Second

	// No visit starts on a guest whose launcher started longer ago than this. It
	// leaves three seconds of pairVisitLimit for that visit and the spare reads.
	// The time after pairVisitLimit is still only for the shutdown.
	pairWarmLife = 8 * time.Second
)

// One guest has enough reads for every visit of a session.
const _ = uint(relay.ProjectReads - pairVisitsMax)

var errPairGuest = errors.New("guest pair lost between visits")

// ServePairWarm is ServePairDemand with a guest that can stay for the next
// visit. A visit within one second of the previous reply gets the same guest,
// whichever URL it uses. No visit starts on a guest whose launcher is older than
// eight seconds.
//
// Every visit makes the checks of ServePairDemand on the live guest: the saved
// files, both jobs and both values, each with a new challenge. Its reply comes
// before that guest ends, so it says nothing about the shutdown. An idle guest is
// checked in the same way once more before it shuts down.
//
// One guest exists at a time. A visit that comes during a shutdown waits for the
// removal of the old copy and then gets a new guest on a new one. Nothing is
// tried again on another guest.
//
// Only a nil result covers the clean end of every guest, the removal of every
// copy, both closed ports and the last check of the saved files.
func ServePairWarm(ctx context.Context, inputs [2]PairInput, bundle, kernel string, visits int, out io.Writer) error {
	return newPairTrial().warm(ctx, inputs, bundle, kernel, visits, out)
}

func (t pairTrial) warm(ctx context.Context, inputs [2]PairInput, bundle, kernel string, visits int, out io.Writer) error {
	if err := checkPairVisits(visits); err != nil {
		return err
	}
	return t.serveSaved(ctx, inputs, bundle, kernel, out, func(ctx context.Context, source *pairSource, server *pairServer) error {
		offer, err := server.share(ctx)
		if err != nil {
			return err
		}
		phase := probe.PairWarm
		if source.saved.idle {
			phase = probe.PairWarmIdle
		}
		burst := &pairBurst{server: server, offer: offer, left: visits, idle: t.lease}
		return burst.run(ctx, func(ctx context.Context) error {
			return t.bootCopy(ctx, source, pairLaunch{phase: phase, bundle: bundle, kernel: kernel, warm: burst.serve})
		})
	})
}

// pairWarmGuest is the live guest of one boot with repeated reads. The jobs load
// both values from the private copy when they start, so a later read shows that
// the same jobs still have them and not that they read the disk again.
type pairWarmGuest struct {
	// read verifies one value with a new challenge between two checks of both
	// jobs. It uses up one turn of that project.
	read  func(ctx context.Context, i int) error
	jobs  func(ctx context.Context) error // requires both jobs
	lost  <-chan struct{}                 // closes with the connection
	until time.Time                       // the last moment to start a visit
	turns int                             // of each project, also after a failure
}

// alive refuses an answer that came with the end of the guest or of ctx.
func (g *pairWarmGuest) alive(ctx context.Context) error {
	select {
	case <-g.lost:
		return errors.Join(errPairGuest, ctx.Err())
	default:
		return ctx.Err()
	}
}

// pairBurst answers the visits of one session with one guest at a time. Only the
// owner of the session uses it. A guest and its copy are therefore gone before
// the next boot starts.
type pairBurst struct {
	server *pairServer
	offer  *statusOffer // admits for both URLs
	left   int          // visits without a verified reply
	idle   time.Duration
	visit  *statusVisit // admitted and not answered yet
}

// run returns nil only after a verified reply to every visit and a clean end of
// every guest. boot passes one new guest to serve and returns after its end. No
// guest and no copy exists while run waits for a visit.
func (b *pairBurst) run(ctx context.Context, boot func(context.Context) error) error {
	for b.left > 0 {
		if b.visit == nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case visit := <-b.offer.admitted:
				b.visit = &visit
			}
		}
		// Refuse a changed source or an ended call before copying the disk.
		err := errors.Join(b.server.current(), ctx.Err())
		if err == nil {
			err = boot(ctx)
		}
		if err == nil {
			err = errors.Join(b.server.current(), ctx.Err())
		}
		if err != nil {
			return b.fail(ctx, err)
		}
	}
	return nil
}

// serve answers the waiting visit and every later one that comes in time. It
// returns nil only if the guest is ready for a shutdown. A visit without a
// verified reply stays in b, for the next guest or for fail.
func (b *pairBurst) serve(ctx context.Context, guest *pairWarmGuest) error {
	for more := true; more; {
		if err := b.verify(ctx, guest); err != nil {
			return err
		}
		visit := *b.visit
		b.visit = nil
		b.left--
		// After the last visit nobody can enter again.
		var next *statusOffer
		if b.left > 0 {
			next = b.offer
		}
		if err := confirmPairVisit(ctx, visit, next); err != nil {
			return err
		}
		if b.left == 0 {
			break
		}
		var err error
		if more, err = b.next(ctx, guest); err != nil {
			return err
		}
	}
	return b.retire(ctx, guest)
}

// verify covers what one reply claims. The guest answers in one order only, so
// both values are read whichever URL got the visit.
func (b *pairBurst) verify(ctx context.Context, guest *pairWarmGuest) error {
	guest.turns++
	if err := b.server.readBoth(ctx, guest.read); err != nil {
		return err
	}
	return guest.alive(ctx)
}

// next reports whether this guest gets another visit. It never does once it was
// idle for too long or is too old. The caller then ends it, even if a visit has
// arrived by now. That visit stays for the next guest.
func (b *pairBurst) next(ctx context.Context, guest *pairWarmGuest) (bool, error) {
	end := b.offer.replied.Add(b.idle)
	if guest.until.Before(end) {
		end = guest.until
	}
	timer := time.NewTimer(time.Until(end))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-guest.lost:
		return false, guest.alive(ctx)
	case <-timer.C:
		return false, nil
	case visit := <-b.offer.admitted:
		b.visit = &visit
		// A delayed owner can get here after the timer should have fired.
		return time.Now().Before(end), nil
	}
}

// retire checks the guest and the source, makes the reads that no visit used and
// checks both again. Guest init accepts a shutdown only after the last of these
// reads. Each of them has its own challenge and must return the saved value too,
// but none of them counts as a visit.
func (b *pairBurst) retire(ctx context.Context, guest *pairWarmGuest) error {
	if err := b.check(ctx, guest); err != nil {
		return err
	}
	for guest.turns < relay.ProjectReads {
		guest.turns++
		for i := range b.server.ports {
			if err := guest.read(ctx, i); err != nil {
				return err
			}
		}
	}
	return b.check(ctx, guest)
}

func (b *pairBurst) check(ctx context.Context, guest *pairWarmGuest) error {
	if err := guest.jobs(ctx); err != nil {
		return err
	}
	if err := b.server.current(); err != nil {
		return err
	}
	return guest.alive(ctx)
}

// fail ends the session. It also answers a visit that arrived while the guest was
// shutting down, because no other guest will. Nobody is admitted after that.
func (b *pairBurst) fail(ctx context.Context, failure error) error {
	if b.visit == nil {
		b.visit = b.offer.retire()
	}
	if b.visit == nil {
		return failure
	}
	return b.server.answer(ctx, *b.visit, failure)
}
