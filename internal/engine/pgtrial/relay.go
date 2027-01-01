//go:build linux || darwin

package pgtrial

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// Reserve the first and last turns for readiness and confirmed shutdown.
const VisitLimit = relay.SeriesLimit - 2

// VisitClient belongs to one host event loop. Do not copy it or call it
// concurrently. Use a fresh series link for each session.
type VisitClient struct {
	link   *relay.Link
	total  int64
	visits int
}

// OpenVisitClient checks the last saved total without recording a visit.
// Any failed exchange closes the link. Reconcile the disk before reopening.
func OpenVisitClient(ctx context.Context, link *relay.Link, prior int64) (*VisitClient, error) {
	c := &VisitClient{link: link, total: prior}
	if prior < 0 || !c.exchange(ctx, '?', 'R', prior) {
		c.abort()
		return nil, errors.New("visit readiness failed")
	}
	return c, nil
}

// Visit records one request. Never replay a failed visit. At the limit
// only Stop remains available.
func (c *VisitClient) Visit(ctx context.Context) (int64, error) {
	if c.visits >= VisitLimit || c.total == math.MaxInt64 {
		return 0, errors.New("visit limit reached")
	}
	if !c.exchange(ctx, 'V', 'A', c.total+1) {
		c.abort()
		return 0, errors.New("visit outcome uncertain")
	}
	c.visits++
	c.total++
	return c.total, nil
}

// Stop waits for database shutdown. On success the link remains available
// to the lifecycle owner, who must still verify job exit and close the link.
func (c *VisitClient) Stop(ctx context.Context) error {
	if !c.exchange(ctx, 'S', 'D', c.total) {
		c.abort()
		return errors.New("visit shutdown unconfirmed")
	}
	c.link = nil
	return nil
}

func (c *VisitClient) abort() {
	if c.link != nil {
		c.link.Close()
		c.link = nil
	}
}

func (c *VisitClient) exchange(ctx context.Context, request, reply byte, want int64) bool {
	if c.link == nil || expired(ctx) != nil {
		return false
	}
	data, err := c.link.Call(ctx, 2, visitFrame(request, c.total))
	return err == nil && expired(ctx) == nil && bytes.Equal(data, visitFrame(reply, want))
}

// ServeVisitRelay owns the supervisor's pipe ends. Use a fresh series
// link and a session deadline. Failure retires the entire link.
func ServeVisitRelay(ctx context.Context, link *relay.Link, prior int64, requests, replies *os.File) error {
	err := withVisitPipes(ctx, replies, requests, func(p *visitPipes) error {
		if link == nil || prior < 0 {
			return relay.ErrProtocol
		}
		p.total = prior
		stopped := false
		for turn := 0; !stopped; turn++ {
			err := link.Respond(ctx, 2, func(call context.Context, data []byte) ([]byte, error) {
				// A canceled call must also interrupt a blocked job exchange.
				stop := context.AfterFunc(call, func() { p.in.Close(); p.out.Close() })
				defer stop()
				if err := expired(call); err != nil {
					return nil, err
				}
				switch {
				case turn == 0:
					if bytes.Equal(data, visitFrame('?', prior)) && p.expect('R') {
						return visitFrame('R', prior), nil
					}
				case bytes.Equal(data, visitFrame('S', p.total)):
					if p.shutdown() {
						stopped = true
						return visitFrame('D', p.total), nil
					}
				case turn <= VisitLimit && p.total < math.MaxInt64 && bytes.Equal(data, visitFrame('V', p.total)):
					if p.visit() {
						return visitFrame('A', p.total), nil
					}
				}
				return nil, relay.ErrProtocol
			})
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && link != nil {
		link.Close()
	}
	return err
}
