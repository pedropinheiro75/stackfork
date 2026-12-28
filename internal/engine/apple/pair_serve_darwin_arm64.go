//go:build enginevm

package apple

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
)

var errPairPublish = errors.New("guest pair URLs not published")

// pairVisitReply confirms one value to its caller without repeating it.
const pairVisitReply = "saved value verified\n"

// pairPort can also withdraw one route and stay reserved for the next one.
type pairPort interface {
	demandPort
	Retire(context.Context, forward.Route) error
}

func reservePairPort(service forward.Service, port int) (pairPort, error) {
	return forward.Reserve(service, port)
}

// pairServer admits one visit to each of two private URLs, in the fixed order
// of the guest. The owner reserved both ports before the first boot.
type pairServer struct {
	ports   [2]pairPort
	routes  [2]forward.Route
	current func() error // refuses changed preparations, claims or records
	out     io.Writer
}

// serve publishes both URLs in one Write and returns nil only after a verified
// reply to one visit of each. The second URL is refused as busy until the
// first value is verified, and each URL is refused as busy after its visit.
// No refused request uses a visit, and no read is ever repeated. The caller
// must trust out, and its Write must not block. The caller also closes the
// ports, which ends every connection that is still open.
func (s *pairServer) serve(ctx context.Context, read func(ctx context.Context, i int) error) error {
	var offers [2]*statusOffer
	for i, port := range s.ports {
		offers[i] = s.offer(i)
		if err := port.Activate(s.routes[i], offers[i].serve); err != nil {
			return err
		}
	}
	if err := s.publish(ctx, offers[:]...); err != nil {
		return err
	}

	for i, offer := range offers {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case visit := <-offer.admitted:
			err := s.verify(ctx, i, read)
			if err == nil && i == 0 {
				// The first client can use the second URL as soon as it has its
				// reply, so open it before that.
				offers[1].busy.Store(false)
			}
			if err := s.answer(ctx, visit, err); err != nil {
				return err
			}
		}
	}
	return nil
}

// offer makes a new private URL on one port. It refuses every visit until its
// owner clears busy.
func (s *pairServer) offer(i int) *statusOffer {
	offer := &statusOffer{host: s.ports[i].Address(), target: "/" + newTrialToken(), admitted: make(chan statusVisit, 1)}
	offer.busy.Store(true)
	return offer
}

// publish opens the first URL and writes all of them in one Write.
func (s *pairServer) publish(ctx context.Context, offers ...*statusOffer) error {
	// The files may have changed while the guest started.
	if err := errors.Join(s.current(), ctx.Err()); err != nil {
		return err
	}
	var lines strings.Builder
	for _, offer := range offers {
		fmt.Fprintf(&lines, "http://%s%s\n", offer.host, offer.target)
	}
	offers[0].busy.Store(false)
	if n, err := io.WriteString(s.out, lines.String()); err != nil || n != lines.Len() {
		return errors.Join(errPairPublish, err)
	}
	return nil
}

// verify reads one value between two checks of everything on the host.
func (s *pairServer) verify(ctx context.Context, i int, read func(context.Context, int) error) error {
	if err := s.current(); err != nil {
		return err
	}
	if err := read(ctx, i); err != nil {
		return err
	}
	return errors.Join(s.current(), ctx.Err())
}

// answer replies to one visit and releases its handler. A canceled owner sends
// nothing. A reply that was not written whole fails the trial.
func (s *pairServer) answer(ctx context.Context, visit statusVisit, failure error) error {
	defer close(visit.done)
	if err := ctx.Err(); err != nil {
		return errors.Join(failure, err)
	}
	if failure != nil {
		_, _ = writeStatusReply(ctx, visit.conn, http.StatusInternalServerError, "")
		return failure
	}
	_, err := writeStatusReply(ctx, visit.conn, http.StatusOK, pairVisitReply)
	return err
}
