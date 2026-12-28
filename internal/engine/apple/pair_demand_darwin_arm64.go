//go:build enginevm

package apple

import (
	"context"
	"errors"
	"io"
	"net/http"
)

// ServePairDemand verifies both values of a finished trial again for each visit
// to one of two private URLs. The number of visits is one to four and covers
// both URLs together. They can come in any order, and one URL can take all of
// them.
//
// The call makes every check of ServePairReopen, takes both ports and writes
// both URLs in one Write. No guest and no copy of the disk exists then or
// between two visits. A visit checks the saved files again and boots one new
// guest on a new private copy. The guest answers in one order only, so the host
// asks it for both values, whichever URL got the visit. The client gets its
// reply after the guest has shut down, its copy is gone and the saved files are
// still the same. A second request gets no visit until that reply is written.
//
// It returns nil only after a verified reply to every visit, with both ports
// closed and after a last check of the saved files. The first failure ends the
// call and is never retried. All visits share the time limit of one reopen. The
// journal stays locked to the end, and nothing under either preparation changes.
func ServePairDemand(ctx context.Context, inputs [2]PairInput, bundle, kernel string, visits int, out io.Writer) error {
	return newPairTrial().demand(ctx, inputs, bundle, kernel, visits, out)
}

func (t pairTrial) demand(ctx context.Context, inputs [2]PairInput, bundle, kernel string, visits int, out io.Writer) error {
	if err := checkPairVisits(visits); err != nil {
		return err
	}
	return t.serveSaved(ctx, inputs, bundle, kernel, out, func(ctx context.Context, source *pairSource, server *pairServer) error {
		return server.demand(ctx, visits, func(ctx context.Context) error {
			return t.readCopy(ctx, source, bundle, kernel, server.readBoth)
		})
	})
}

// demand publishes both URLs and calls read once for each visit to either of
// them. The first offer admits for both, so that two clients can never get the
// last visit together. The caller also closes the ports, which releases a client
// that was admitted but got no reply.
func (s *pairServer) demand(ctx context.Context, visits int, read func(context.Context) error) error {
	offer, err := s.share(ctx)
	if err != nil {
		return err
	}
	for left := visits; left > 0; left-- {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case visit := <-offer.admitted:
			// Refuse a changed source or an ended call before copying the disk.
			err := errors.Join(s.current(), ctx.Err())
			if err == nil {
				err = read(ctx)
			}
			if err == nil {
				err = errors.Join(s.current(), ctx.Err())
			}
			if err != nil {
				return s.answer(ctx, visit, err)
			}
			// After the last visit nobody can enter again.
			var next *statusOffer
			if left > 1 {
				next = offer
			}
			if err := confirmPairVisit(ctx, visit, next); err != nil {
				return err
			}
		}
	}
	return nil
}

// share publishes both URLs with one admission. Every visit to either of them
// reaches the owner through the returned offer.
func (s *pairServer) share(ctx context.Context) (*statusOffer, error) {
	offers := [2]*statusOffer{s.offer(0), s.offer(1)}
	offers[1].first = offers[0]
	for i, port := range s.ports {
		if err := port.Activate(s.routes[i], offers[i].serve); err != nil {
			return nil, err
		}
	}
	// This opens the first offer, and so both URLs.
	if err := s.publish(ctx, offers[:]...); err != nil {
		return nil, err
	}
	return offers[0], nil
}

// confirmPairVisit sends the verified reply of one visit and releases its
// handler. The visit lasts until the whole reply is written. Only then does next
// admit another one, if it is set, without waiting for this client to close. The
// end of the write is also in next.replied, without that wait. A failed, short or
// canceled write admits nobody and is an error.
func confirmPairVisit(ctx context.Context, visit statusVisit, next *statusOffer) error {
	defer close(visit.done)
	whole := false
	written, err := sendStatusReply(ctx, visit.conn, http.StatusOK, pairVisitReply, func() {
		whole = true
		if next != nil {
			next.busy.Store(false)
		}
	})
	if err == nil && !whole {
		return io.ErrShortWrite
	}
	if next != nil {
		next.replied = written
	}
	return err
}

// readBoth asks one guest for both values in its fixed order. It is the serve of
// a boot without clients of its own.
func (s *pairServer) readBoth(ctx context.Context, read func(ctx context.Context, i int) error) error {
	for i := range s.ports {
		if err := s.verify(ctx, i, read); err != nil {
			return err
		}
	}
	return nil
}
