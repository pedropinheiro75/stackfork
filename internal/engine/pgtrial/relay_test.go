//go:build linux || darwin

package pgtrial

import (
	"context"
	"fmt"
	"math"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func visitLinks(t *testing.T) (*relay.Link, *relay.Link) {
	t.Helper()
	return visitRouteLinks(t, relay.Route{Project: [32]byte{1}, Generation: 1, Service: 1})
}

func visitRouteLinks(t *testing.T, route relay.Route) (*relay.Link, *relay.Link) {
	t.Helper()
	a, b := net.Pipe()
	key := relay.NewKey()
	host, err := relay.OpenSeries(a, relay.Host, route, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { host.Close() })
	guest, err := relay.OpenSeries(b, relay.Guest, route, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { guest.Close() })
	return host, guest
}

func TestVisitRelay(t *testing.T) {
	for _, tc := range []struct {
		name           string
		prior, initial int64
		count          int
		fail           string
	}{
		{"fresh", 0, 0, 2, ""},
		{"resume", 2, 2, 1, ""},
		{"quiet", 2, 2, 0, ""},
		{"full series", 0, 0, VisitLimit, ""},
		{"overflow", math.MaxInt64, math.MaxInt64, 0, ""},
		{"stale", 1, 2, 0, "prior"},
		{"commit lost", 0, 0, 1, "lost commit"},
		{"shutdown failed", 2, 2, 1, "stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			host, guest := visitLinks(t)
			req, send := visitPipe(t)
			read, res := visitPipe(t)
			db := visitFixture{fixture: fixture{t: t, fail: tc.fail}, initial: fmt.Sprintln(tc.initial)}
			for i := range tc.count {
				db.receipts = append(db.receipts, fmt.Sprintf("committed|%d\n", tc.initial+int64(i+1)))
			}
			job := make(chan error, 1)
			bridge := make(chan error, 1)
			go func() { job <- ServeVisitPipes(ctx, &db, tc.initial == 0, req, res) }()
			go func() { bridge <- ServeVisitRelay(ctx, guest, tc.prior, send, read) }()
			client, err := OpenVisitClient(ctx, host, tc.prior)
			if (err != nil) != (tc.fail == "prior") {
				t.Fatalf("open: %v", err)
			}
			for i := range tc.count {
				var got int64
				got, err = client.Visit(ctx)
				if tc.fail == "lost commit" {
					if err == nil || got != 0 {
						t.Fatal("reported commit")
					}
					break
				}
				if err != nil || got != tc.initial+int64(i+1) {
					t.Fatalf("visit %d: %v", got, err)
				}
			}
			if tc.count == VisitLimit || tc.prior == math.MaxInt64 {
				if _, e := client.Visit(ctx); e == nil {
					t.Fatal("excess visit")
				}
			}
			if err == nil {
				err = client.Stop(ctx)
			}
			for _, e := range []error{err, <-bridge, <-job} {
				if (e != nil) != (tc.fail != "") {
					t.Fatalf("unexpected result: %v", e)
				}
			}
			checkVisitClosed(t, req, res, send, read)
			if ctx.Err() != nil || strings.Count(strings.Join(db.calls, " "), "insert") != tc.count || db.calls[len(db.calls)-1] != "stop" {
				t.Fatal(ctx.Err(), db.calls)
			}
			if client != nil {
				if _, e := client.Visit(ctx); e == nil || client.Stop(ctx) == nil {
					t.Fatal("reused client")
				}
			}
			if tc.fail == "" {
				select {
				case <-host.Done():
					t.Fatal("closed lifecycle link")
				default:
				}
			}
		})
	}
}

func TestVisitRelayBadTurn(t *testing.T) {
	for _, data := range [][]byte{{'V'}, visitFrame('V', 1), visitFrame('?', 0), visitFrame('S', 1), append(visitFrame('V', 0), 0)} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		req, send := visitPipe(t)
		read, res := visitPipe(t)
		host, guest := visitLinks(t)
		peer := visitPipes{in: req, out: res}
		done := make(chan error, 1)
		go func() { done <- ServeVisitRelay(ctx, guest, 0, send, read) }()
		if peer.send('R') != nil {
			t.Fatal("ready")
		}
		if _, err := OpenVisitClient(ctx, host, 0); err != nil {
			t.Fatal(err)
		}
		_, err := host.Call(ctx, 2, data)
		if err == nil || <-done == nil || ctx.Err() != nil || !peer.end() {
			t.Fatalf("unexpected traffic for %x", data)
		}
		cancel()
	}
}

func TestVisitRelayCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, send := visitPipe(t)
	read, res := visitPipe(t)
	host, guest := visitLinks(t)
	peer := visitPipes{in: req, out: res}
	done := make(chan error, 1)
	go func() { done <- ServeVisitRelay(ctx, guest, 0, send, read) }()
	if peer.send('R') != nil {
		t.Fatal("ready")
	}
	client, err := OpenVisitClient(ctx, host, 0)
	if err != nil {
		t.Fatal(err)
	}
	call, abort := context.WithCancel(ctx)
	defer abort()
	failed := make(chan error, 1)
	go func() { _, err := client.Visit(call); failed <- err }()
	if err := req.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil || !peer.expect('V') {
		t.Fatal("no request", err)
	}
	abort()
	if <-failed == nil || <-done == nil || !peer.end() || ctx.Err() != nil {
		t.Fatal("relay did not abort")
	}
	checkVisitClosed(t, send, read)
	if _, err := client.Visit(ctx); err == nil {
		t.Fatal("replayed visit")
	}
}

func TestVisitRelayBadAck(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	host, guest := visitLinks(t)
	done := make(chan error, 1)
	go func() {
		for _, tag := range []byte{'R', 'A'} {
			if err := guest.Respond(ctx, 2, func(context.Context, []byte) ([]byte, error) { return visitFrame(tag, 0), nil }); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	client, err := OpenVisitClient(ctx, host, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Visit(ctx); err == nil || <-done != nil || ctx.Err() != nil {
		t.Fatal("accepted stale acknowledgement")
	}
	select {
	case <-host.Done():
	default:
		t.Fatal("live link after stale acknowledgement")
	}
}

func TestVisitRelayRefusal(t *testing.T) {
	for _, reason := range []string{"negative", "nil link", "no deadline", "cancelled", "visit first", "wrong prior"} {
		t.Run(reason, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			host, guest := visitLinks(t)
			req, send := visitPipe(t)
			read, _ := visitPipe(t)
			var prior int64
			switch reason {
			case "negative":
				prior = -1
				if c, err := OpenVisitClient(ctx, host, prior); c != nil || err == nil {
					t.Fatal("negative prior")
				}
			case "nil link":
				guest = nil
				if c, err := OpenVisitClient(ctx, nil, 0); c != nil || err == nil {
					t.Fatal("nil link")
				}
			case "no deadline":
				ctx = context.Background()
			case "cancelled":
				cancel()
			case "visit first", "wrong prior":
				data := visitFrame('V', 0)
				if reason == "wrong prior" {
					data = visitFrame('?', 1)
				}
				done := make(chan error, 1)
				go func() { _, err := host.Call(ctx, 2, data); done <- err }()
				defer func() {
					if <-done == nil || ctx.Err() != nil {
						t.Fatal("unexpected admission")
					}
				}()
			}
			if err := ServeVisitRelay(ctx, guest, prior, send, read); err == nil {
				t.Fatal("accepted invalid input")
			}
			checkVisitClosed(t, send, read)
			peer := visitPipes{in: req}
			if !peer.end() {
				t.Fatal("unexpected frame")
			}
		})
	}
}
