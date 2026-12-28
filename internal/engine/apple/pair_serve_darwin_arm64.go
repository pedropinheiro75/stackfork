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

// pairServer admits one visit to each of two private URLs, in the fixed order
// of the guest. The owner reserved both ports before the first boot.
type pairServer struct {
	ports   [2]demandPort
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
	var lines strings.Builder
	for i, port := range s.ports {
		offers[i] = &statusOffer{host: port.Address(), target: "/" + newTrialToken(), admitted: make(chan statusVisit, 1)}
		offers[i].busy.Store(true)
		if err := port.Activate(s.routes[i], offers[i].serve); err != nil {
			return err
		}
		fmt.Fprintf(&lines, "http://%s%s\n", offers[i].host, offers[i].target)
	}
	// The files may have changed while the guest started.
	if err := errors.Join(s.current(), ctx.Err()); err != nil {
		return err
	}
	offers[0].busy.Store(false)
	if n, err := io.WriteString(s.out, lines.String()); err != nil || n != lines.Len() {
		return errors.Join(errPairPublish, err)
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
