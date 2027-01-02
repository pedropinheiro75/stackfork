//go:build linux || darwin

package pgtrial

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"os"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// Reserve the first and last turns for readiness and confirmed shutdown.
const VisitLimit = relay.SeriesLimit - 2

// VisitClient belongs to one host event loop. Do not copy it or call it
// concurrently. Use a fresh series link for each session.
type VisitClient struct {
	link    *relay.Link
	control [32]byte
	total   int64
	visits  int
}

// OpenVisitClient checks the last saved total without recording a visit.
// Any failed exchange closes the link. Reconcile the disk before reopening.
func OpenVisitClient(ctx context.Context, link *relay.Link, prior int64) (*VisitClient, error) {
	c := &VisitClient{link: link, total: prior}
	if prior < 0 || c.exchange(ctx, '?', visitFrame('R', prior)) == nil {
		c.abort()
		return nil, errors.New("visit readiness failed")
	}
	return c, nil
}

// Visit records one request. Never replay a failed visit. At the limit
// only Stop remains available.
func (c *VisitClient) Visit(ctx context.Context) (int64, error) {
	if _, err := c.record(ctx, 'V'); err != nil {
		return 0, err
	}
	return c.total, nil
}

// VisitJSON requests one visit from the diskless application. Never
// retry a failed request, even with the direct database protocol.
func (c *VisitClient) VisitJSON(ctx context.Context) ([]byte, error) {
	return c.record(ctx, 'J')
}

func (c *VisitClient) record(ctx context.Context, tag byte) ([]byte, error) {
	if c.visits >= VisitLimit || c.total == math.MaxInt64 {
		return nil, errors.New("visit limit reached")
	}
	want := visitFrame('A', c.total+1)
	if tag == 'J' {
		want = visitJSON(c.total + 1)
	}
	data := c.exchange(ctx, tag, want)
	if data == nil {
		c.abort()
		return nil, errors.New("visit outcome uncertain")
	}
	c.visits++
	c.total++
	return data, nil
}

// Stop waits for database shutdown. On success the link remains available
// to the lifecycle owner, who must still verify job exit and close the link.
func (c *VisitClient) Stop(ctx context.Context) error {
	if c.exchange(ctx, 'S', visitFrame('D', c.total)) == nil {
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

func (c *VisitClient) exchange(ctx context.Context, request byte, want []byte) []byte {
	if c.link == nil || expired(ctx) != nil {
		return nil
	}
	data, err := c.link.Call(ctx, 2, visitFrame(request, c.total))
	if err != nil || expired(ctx) != nil || !bytes.Equal(data, want) {
		return nil
	}
	return data
}

// ServeVisitRelay owns the supervisor's pipe ends. Use a fresh series
// link and a session deadline. Failure retires the entire link.
func ServeVisitRelay(ctx context.Context, link *relay.Link, prior int64, requests, replies *os.File) error {
	return serveRelay(ctx, link, prior, requests, replies, 'V', false)
}

// ServeVisitAppRelay connects the supervisor to RunVisitApp. Only JSON
// visits are valid on this route. It owns both application pipe ends.
func ServeVisitAppRelay(ctx context.Context, link *relay.Link, prior int64, requests, replies *os.File) error {
	return serveRelay(ctx, link, prior, requests, replies, 'J', false)
}

// ServeVisitAppSession takes both supervisor pipe ends after ReceiveVisitBoot
// and job startup. Give it exclusive use of the lifecycle stream until the
// host has opened its client. The session deadline covers startup and visits.
func ServeVisitAppSession(ctx context.Context, link *relay.Link, prior int64, requests, replies *os.File) error {
	return serveRelay(ctx, link, prior, requests, replies, 'J', true)
}

func serveRelay(ctx context.Context, link *relay.Link, prior int64, requests, replies *os.File, tag byte, announce bool) error {
	err := withVisitPipes(ctx, replies, requests, func(p *visitPipes) error {
		if link == nil || prior < 0 {
			return relay.ErrProtocol
		}
		p.total = prior
		if announce {
			// RunVisitApp only reports readiness after checking the database.
			// Read once, before the host starts the first turn's timeout.
			if !p.expect('R') {
				return relay.ErrProtocol
			}
			if err := bootExchange(ctx, link, func() error {
				_, err := link.Write([]byte{VisitBootReady})
				return err
			}); err != nil {
				return err
			}
		}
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
					if bytes.Equal(data, visitFrame('?', prior)) && (announce || p.expect('R')) {
						return visitFrame('R', prior), nil
					}
				case bytes.Equal(data, visitFrame('S', p.total)):
					if p.shutdown() {
						stopped = true
						return visitFrame('D', p.total), nil
					}
				case turn > VisitLimit || p.total == math.MaxInt64 || !bytes.Equal(data, visitFrame(tag, p.total)):
					return nil, relay.ErrProtocol
				case tag == 'V':
					if p.visit() {
						return visitFrame('A', p.total), nil
					}
				case p.send('J') == nil:
					p.total++
					want := visitJSON(p.total)
					reply := make([]byte, len(want))
					if _, err := io.ReadFull(p.in, reply); err == nil && bytes.Equal(reply, want) {
						return reply, nil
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
