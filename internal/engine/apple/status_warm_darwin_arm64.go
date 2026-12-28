//go:build enginevm

package apple

import (
	"context"
	"errors"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

const (
	// statusWarmIdle is how long a guest waits for another visit after the
	// end of a reply, also while that client keeps its connection open. Its
	// shutdown starts then and takes its own time.
	statusWarmIdle = time.Second

	// No visit starts on a guest that booted longer ago than this. The
	// launcher exits after 15 seconds, so five are left for that visit, the
	// rest of the series and the shutdown.
	statusWarmLife = 10 * time.Second
)

// One series has room for every visit of a session.
const _ = uint(buildstatus.SeriesLimit - statusVisitsMax)

var errStatusGuest = errors.New("build status guest lost between visits")

// statusGuest is the live guest of one boot with a series of reads. The
// record comes from the private copy of the disk. The guest program loads it
// when it starts, so a later read shows that this program still has it and
// not that it read the disk again.
type statusGuest struct {
	session statusSession
	link    *relay.Link
	job     func() error // checks the only job in the guest
	source  func() error // checks the original files and the checkout
	until   time.Time    // the last moment to start a visit
	reads   int          // the part of the series that is used up
}

// read uses up one part of the series, also when it fails.
func (g *statusGuest) read(ctx context.Context) error {
	g.reads++
	return g.session.read(ctx, g.link)
}

// verify covers what one reply claims. The guest is still running then, so a
// reply says nothing about its shutdown.
func (g *statusGuest) verify(ctx context.Context) error {
	if err := g.source(); err != nil {
		return err
	}
	if err := g.read(ctx); err != nil {
		return err
	}
	if err := g.job(); err != nil {
		return err
	}
	if err := g.source(); err != nil {
		return err
	}
	return ctx.Err()
}

// drain makes the reads that no visit used. Guest init accepts a shutdown
// only after the whole series. Each of these reads has its own challenge and
// must return the record too, but none of them counts as a visit.
func (g *statusGuest) drain(ctx context.Context) error {
	for g.reads < buildstatus.SeriesLimit {
		if err := g.read(ctx); err != nil {
			return err
		}
	}
	return nil
}

// statusBurst answers the visits of one session with one guest at a time.
// Only the owner of the session calls it. A guest and its copy of the disk
// are therefore gone before the next boot starts, and a visit that arrives
// during a shutdown waits for that boot.
type statusBurst struct {
	offer      *statusOffer
	left       int // visits without a verified reply
	idle, life time.Duration
	visit      *statusVisit // admitted and not answered yet
}

// run returns nil only after a verified reply to every visit and a clean end
// of every guest. No VM or copy exists while it waits for a visit here.
func (b *statusBurst) run(ctx context.Context, source *statusSource, temp string, power func() (powerState, error)) error {
	for b.left > 0 {
		if b.visit == nil {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case visit := <-b.offer.admitted:
				b.visit = &visit
			}
		}
		// Refuse a changed source before copying or booting it.
		err := source.check(ctx)
		if err == nil {
			err = source.boot(ctx, temp, power, b)
		}
		if err != nil {
			return b.fail(ctx, err)
		}
	}
	return nil
}

// serve answers the waiting visit and every later one that comes in time. It
// leaves the guest ready for a shutdown. A visit without a verified reply
// stays in b, for the next guest or for fail.
func (b *statusBurst) serve(ctx context.Context, guest *statusGuest) error {
	for more := true; more; {
		if err := guest.verify(ctx); err != nil {
			return err
		}
		visit := *b.visit
		b.visit = nil
		b.left--
		if err := b.offer.finish(ctx, visit, nil, b.left > 0); err != nil {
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
	return guest.drain(ctx)
}

// next reports whether this guest gets another visit. It never does once it
// was idle for too long or is too old. The caller then ends it, even if a
// visit has arrived by now. That visit stays for the next guest.
func (b *statusBurst) next(ctx context.Context, guest *statusGuest) (bool, error) {
	end := b.offer.replied.Add(b.idle)
	if guest.until.Before(end) {
		end = guest.until
	}
	timer := time.NewTimer(time.Until(end))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-guest.link.Done():
		return false, errStatusGuest
	case <-timer.C:
		return false, nil
	case visit := <-b.offer.admitted:
		b.visit = &visit
		// A delayed owner can get here after the timer should have fired.
		return time.Now().Before(end), nil
	}
}

// fail ends the session. It also answers a visit that arrived while the
// guest was shutting down, because no other guest will. Nobody is admitted
// after that.
func (b *statusBurst) fail(ctx context.Context, failure error) error {
	if b.visit == nil {
		b.visit = b.offer.retire()
	}
	if b.visit == nil {
		return failure
	}
	return b.offer.finish(ctx, *b.visit, failure, false)
}
