//go:build linux || darwin

package pgtrial

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func TestVisitApp(t *testing.T) {
	for _, tc := range []struct {
		name           string
		generation     uint64
		prior, initial int64
		count          int
		failure        string
	}{
		{"fresh", 2, 0, 0, 2, ""},
		{"empty reopen", 3, 0, 0, 1, ""},
		{"resume", 3, 2, 2, 1, ""},
		{"second wake", 4, 3, 3, 1, ""},
		{"later wake", 3, 975, 975, 2, ""},
		{"quiet", 3, 2, 2, 0, ""},
		{"full", 2, 0, 0, VisitLimit, ""},
		{"wrong prior", 3, 1, 2, 0, "prior"},
		{"lost commit", 3, 2, 2, 1, "lost commit"},
		{"shutdown", 3, 2, 2, 0, "stop"},
		{"direct request", 3, 2, 2, 0, "direct"},
		{"stale after visit", 3, 2, 2, 1, "stale"},
		{"guest limit", 2, 0, 0, VisitLimit, "limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			fresh := tc.generation == 2
			store, start := visitStart(t)
			for start.Generation < tc.generation {
				start = visitWake(t, store, start)
			}
			want := VisitBoot{Fresh: fresh, Prior: tc.prior, Control: [32]byte{31: 5}}
			route := relay.Route{Project: start.Project, Generation: start.Generation, Service: 1}
			host, guest := visitRouteLinks(t, route)
			launch, endLaunch := context.WithCancel(ctx)
			defer endLaunch()
			var client *VisitClient
			opened := make(chan error, 1)
			go func() {
				var err error
				client, err = want.OpenClient(launch, host, store, start)
				opened <- err
			}()
			boot, err := ReceiveVisitBoot(launch, guest, route, want.Control)
			if err != nil || boot != want {
				t.Fatal("boot mismatch", err)
			}
			in, send := visitPipe(t)
			read, out := visitPipe(t)
			req, write := visitPipe(t)
			receive, res := visitPipe(t)
			db := visitFixture{fixture: fixture{t: t, fail: tc.failure}, initial: fmt.Sprintln(tc.initial)}
			for i := range tc.count {
				db.receipts = append(db.receipts, fmt.Sprintf("committed|%d\n", tc.initial+int64(i+1)))
			}
			done := make(chan error, 3)
			go func() { done <- ServeVisitPipes(ctx, &db, boot.Fresh, req, res) }()
			go func() { done <- RunVisitApp(ctx, boot.Prior, in, out, write, receive) }()
			go func() { done <- ServeVisitAppSession(ctx, guest, boot.Prior, send, read) }()
			err = <-opened
			endLaunch()
			if (err != nil) != (tc.failure == "prior") {
				t.Fatalf("open: %v", err)
			}
			for i := range tc.count {
				var body []byte
				body, err = client.VisitJSON(ctx)
				if tc.failure == "lost commit" {
					if err == nil || body != nil {
						t.Fatal("reported uncertain visit")
					}
					if _, retry := client.VisitJSON(ctx); retry == nil {
						t.Fatal("replayed uncertain visit")
					}
					break
				}
				want := fmt.Sprintf(`{"visits":%d}`, tc.initial+int64(i+1))
				if err != nil || string(body) != want {
					t.Fatalf("got %s, %v, want %s", body, err, want)
				}
			}
			if err == nil {
				switch tc.failure {
				case "direct":
					_, err = client.Visit(ctx)
				case "stale":
					_, err = host.Call(ctx, 2, visitFrame('J', tc.prior))
				case "limit":
					_, err = host.Call(ctx, 2, visitFrame('J', VisitLimit))
				default:
					err = client.Stop(ctx)
				}
			}
			for _, result := range []error{err, <-done, <-done, <-done} {
				if (result != nil) != (tc.failure != "") {
					t.Fatalf("unexpected result %v", result)
				}
			}
			checkVisitClosed(t, in, out, write, receive, req, res, send, read)
			if slices.Contains(db.calls, "create") != fresh || slices.Contains(db.calls, "count") == fresh {
				t.Fatal("wrong table operation", db.calls)
			}
			if ctx.Err() != nil || strings.Count(strings.Join(db.calls, " "), "insert") != tc.count || db.calls[len(db.calls)-1] != "stop" {
				t.Fatal(ctx.Err(), db.calls)
			}
			if tc.failure == "" {
				if err := guest.SetDeadline(time.Now().Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				if _, err := host.Write([]byte{'K'}); err != nil {
					t.Fatal(err)
				}
				var ack [1]byte
				if _, err := io.ReadFull(guest, ack[:]); err != nil || ack[0] != 'K' {
					t.Fatal("lost lifecycle stream", err)
				}
			}
		})
	}
}

func TestVisitAppReadiness(t *testing.T) {
	for _, name := range []string{"wrong count", "wrong tag", "short", "cancel", "host mismatch"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			host, guest := visitLinks(t)
			req, send := visitPipe(t)
			read, res := visitPipe(t)
			deadline := time.Now().Add(2 * time.Second)
			if host.SetDeadline(deadline) != nil || req.SetReadDeadline(deadline) != nil {
				t.Fatal("set deadline")
			}
			frame := visitFrame('R', 3)
			switch name {
			case "wrong count":
				frame = visitFrame('R', 4)
			case "wrong tag":
				frame[0] = 'A'
			case "short", "cancel":
				frame = frame[:5]
			}
			if _, err := res.Write(frame); err != nil {
				t.Fatal(err)
			}
			if name == "short" {
				res.Close()
			}
			done := make(chan error, 1)
			go func() { done <- ServeVisitAppSession(ctx, guest, 3, send, read) }()
			var ready [1]byte
			if name == "cancel" {
				cancel()
			}
			n, err := host.Read(ready[:])
			if name == "host mismatch" {
				if n != 1 || err != nil || ready[0] != VisitBootReady {
					t.Fatal("missing readiness", n, err)
				}
				if _, err := host.Call(ctx, 2, visitFrame('?', 4)); err == nil {
					t.Fatal("accepted wrong host count")
				}
			} else if n != 0 || (err != io.EOF && err != relay.ErrProtocol) {
				t.Fatal("expected closure without readiness", n, err)
			}
			peer := visitPipes{in: req}
			if err := <-done; err == nil || !peer.end() || time.Now().After(deadline) {
				t.Fatal("expected prompt refusal without a request", err)
			}
			checkVisitClosed(t, send, read)
		})
	}
}

func TestVisitAppBadReceipt(t *testing.T) {
	for _, tc := range []string{"stale", "truncated", "cancel", "wrong route"} {
		t.Run(tc, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			host, guest := visitLinks(t)
			req, send := visitPipe(t)
			read, res := visitPipe(t)
			peer := visitPipes{in: req, out: res}
			serve := ServeVisitAppRelay
			if tc == "wrong route" {
				serve = ServeVisitRelay
			}
			done := make(chan error, 1)
			go func() { done <- serve(ctx, guest, 0, send, read) }()
			if err := peer.send('R'); err != nil {
				t.Fatal(err)
			}
			client, err := OpenVisitClient(ctx, host, 0)
			if err != nil {
				t.Fatal(err)
			}
			call, abort := context.WithCancel(ctx)
			defer abort()
			failed := make(chan bool, 1)
			go func() { body, e := client.VisitJSON(call); failed <- body == nil && e != nil }()
			if err := req.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if tc != "wrong route" && !peer.expect('J') {
				t.Fatal("missing app request")
			}
			switch tc {
			case "cancel":
				abort()
			case "truncated":
				_, err = res.WriteString(`{"visits":1`)
				res.Close()
			case "stale":
				_, err = res.WriteString(`{"visits":0}`)
			}
			if err != nil || !<-failed || <-done == nil || !peer.end() || ctx.Err() != nil {
				t.Fatal("invalid visit accepted", err)
			}
		})
	}
}

func TestVisitAppPipeOwnership(t *testing.T) {
	for _, tc := range []string{"alias", "invalid outer", "idle cancel"} {
		t.Run(tc, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			in, _ := visitPipe(t)
			read, out := visitPipe(t)
			req, write := visitPipe(t)
			receive, res := visitPipe(t)
			switch tc {
			case "alias":
				if RunVisitApp(ctx, 0, in, out, write, in) == nil {
					t.Fatal("shared descriptor accepted")
				}
				checkVisitClosed(t, in, out, write)
			case "invalid outer":
				if RunVisitApp(ctx, 0, nil, out, write, receive) == nil {
					t.Fatal("missing reader accepted")
				}
				checkVisitClosed(t, out, write, receive)
			case "idle cancel":
				done := make(chan error, 1)
				go func() { done <- RunVisitApp(ctx, 0, in, out, write, receive) }()
				peer := visitPipes{in: read, out: res}
				deadline := time.Now().Add(time.Second)
				if read.SetReadDeadline(deadline) != nil || req.SetReadDeadline(deadline) != nil || peer.send('R') != nil || !peer.expect('R') {
					t.Fatal("no readiness")
				}
				cancel()
				peer.in = req
				if !peer.end() || <-done == nil {
					t.Fatal("unexpected database request or clean stop")
				}
				checkVisitClosed(t, in, out, write, receive)
			}
		})
	}
}
