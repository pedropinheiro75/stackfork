package main

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

const (
	seriesIdle   = 5 * time.Second
	replaceAfter = seriesIdle - time.Second
	// The launcher stops at 15 seconds. At most three four-second gaps fit.
	seriesSpares = 3
)

// Only one turn owns this client. The sockets all come from the same
// private namespace. No caller may supply an address or retry a failed GET.
type seriesClient struct {
	service *service
	route   relay.Route
	unused  []int
	conn    net.Conn
	reader  *bufio.Reader
	started time.Time
}

func (s *service) newSeriesClient(route relay.Route, fd int) *seriesClient {
	sockets := append([]int{fd}, s.spares...)
	s.spares = nil
	return &seriesClient{service: s, route: route, unused: sockets}
}

func (c *seriesClient) close() (err error) {
	if c.conn != nil {
		err = c.conn.Close()
	}
	for _, fd := range c.unused {
		err = errors.Join(err, syscall.Close(fd))
	}
	return err
}

func (c *seriesClient) get(ctx context.Context, path string, last bool) ([]byte, error) {
	// Measure from the start of the previous request. The server starts
	// its idle timer later, after it finishes the response.
	if c.conn != nil && time.Since(c.started) >= replaceAfter {
		old := c.conn
		c.conn, c.reader = nil, nil
		if err := old.Close(); err != nil {
			return nil, err
		}
	}
	if c.conn == nil {
		if len(c.unused) == 0 {
			return nil, errors.New("series socket limit")
		}
		file := os.NewFile(uintptr(c.unused[0]), "series-client")
		c.unused = c.unused[1:]
		conn, err := c.service.connect(c.route, file)
		// net.FileConn duplicates the descriptor. Drop the original now
		// so cancellation can interrupt the handler by closing conn alone.
		closeErr := file.Close()
		c.conn = conn
		if err != nil || closeErr != nil {
			return nil, errors.Join(err, closeErr)
		}
		c.reader = bufio.NewReader(conn)
	}
	c.started = time.Now()
	if err := c.conn.SetDeadline(c.started.Add(time.Second)); err != nil {
		return nil, err
	}
	return c.service.fetchRequest(ctx, c.conn, c.reader, path, last)
}
