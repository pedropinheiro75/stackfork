package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func serveChunks(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.RequestURI, "/stream/")
	if len(token) != 32 || r.ContentLength != probe.Length {
		panic(http.ErrAbortHandler)
	}
	var b [probe.Size]byte
	for i := range probe.Chunks {
		if _, err := io.ReadFull(r.Body, b[:]); err != nil || string(b[:]) != probe.Chunk(token, i) {
			panic(http.ErrAbortHandler)
		}
	}
	w.Header().Set("Content-Length", fmt.Sprint(probe.Length))
	for i := range probe.Chunks {
		if _, err := io.WriteString(w, probe.Chunk(token, probe.Chunks-1-i)); err != nil {
			return
		}
	}
}

func (s *service) transfer(ctx context.Context, link *relay.Link, id byte, route relay.Route, file *os.File) error {
	return link.ServeExchange(ctx, id, func(ctx context.Context, p []byte, stream *relay.Stream) error {
		return s.exchange(ctx, route, file, p, stream)
	})
}

func (s *service) exchange(ctx context.Context, route relay.Route, file *os.File, p []byte, stream *relay.Stream) error {
	token := string(p)
	if _, err := hex.DecodeString(token); len(token) != 32 || err != nil {
		return relay.ErrProtocol
	}
	c, err := s.connect(route, file)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if s.mode == probe.UploadClose {
		return s.pause.relayUpload(ctx, c, stream)
	}
	if s.mode == probe.ClientClose || s.mode == probe.StopProject {
		if err := stream.Receive(func([]byte) error { return relay.ErrProtocol }); err != nil {
			return err
		}
		return s.partialResponse(ctx, c, stream)
	}
	return roundTrip(c, token, stream)
}

func (s *service) partialResponse(ctx context.Context, c net.Conn, stream *relay.Stream) error {
	if _, err := io.WriteString(c, "GET /partial HTTP/1.1\r\nHost: api\r\nConnection: close\r\n\r\n"); err != nil {
		return err
	}
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength != 8 {
		return errors.New("bad partial response")
	}
	return s.pause.readPrefix(ctx, res.Body, stream)
}

func roundTrip(c net.Conn, token string, stream *relay.Stream) error {
	if _, err := fmt.Fprintf(c, "POST /stream/%s HTTP/1.1\r\nHost: api\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", token, probe.Length); err != nil {
		return err
	}
	count := 0
	if err := stream.Receive(func(p []byte) error {
		if count >= probe.Chunks || string(p) != probe.Chunk(token, count) {
			return relay.ErrProtocol
		}
		count++
		_, err := c.Write(p)
		return err
	}); err != nil {
		return err
	}
	if count != probe.Chunks {
		return relay.ErrProtocol
	}
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength != probe.Length {
		return errors.New("bad stream response")
	}
	var b [probe.Size]byte
	for range probe.Chunks {
		if _, err := io.ReadFull(res.Body, b[:]); err != nil {
			return err
		}
		if err := stream.Send(b[:]); err != nil {
			return err
		}
	}
	return stream.Finish()
}

// Acknowledge the first block only when the service has read it. The
// client then closes its socket and the relay must cancel this read.
func (p *pausedExchange) relayUpload(ctx context.Context, c net.Conn, s *relay.Stream) error {
	if _, err := io.WriteString(c, "POST /upload HTTP/1.1\r\nHost: api\r\nContent-Length: 8\r\nConnection: close\r\n\r\n"); err != nil {
		return err
	}
	accepted := false
	err := s.Receive(func(b []byte) error {
		if accepted || string(b) != "part" {
			return relay.ErrProtocol
		}
		if _, err := c.Write(b); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-p.read:
			accepted = true
			return nil
		}
	})
	if accepted && err == context.Canceled && ctx.Err() == context.Canceled {
		return errInterrupted
	}
	return errors.New("upload did not end on cancellation")
}
