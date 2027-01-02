//go:build linux || darwin

package pgtrial

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func TestVisitLinkReceive(t *testing.T) {
	store, start := visitStart(t)
	want := VisitBoot{Fresh: true, Control: [32]byte{7}}
	raw, err := want.Encode(store, start)
	if err != nil {
		t.Fatal(err)
	}
	route := relay.Route{Project: start.Project, Generation: start.Generation, Service: 1}
	for _, name := range []string{"split", "wrong project", "wrong generation", "wrong digest", "bad operation", "truncated"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			host, guest := visitRouteLinks(t, route)
			expected, control := route, want.Control
			data := append([]byte(nil), raw...)
			switch name {
			case "wrong project":
				expected.Project[1]++
			case "wrong generation":
				expected.Generation++
			case "wrong digest":
				control[1]++
			case "bad operation":
				data[1] = 0
			}
			// The relay drains one control fragment before reading the next.
			sent := make(chan error, 1)
			go func() {
				_, err := host.Write(data[:7])
				if err == nil && name != "truncated" {
					_, err = host.Write(data[7:])
				}
				if name == "truncated" || err != nil {
					host.Close()
				}
				sent <- err
			}()
			got, err := ReceiveVisitBoot(ctx, guest, expected, control)
			if sendErr := <-sent; sendErr != nil {
				t.Fatal(sendErr)
			}
			if name == "split" {
				if err != nil || got != want {
					t.Fatal(got, err)
				}
				return
			}
			refused := errors.Is(err, errVisitBoot)
			if name == "truncated" {
				// Closing net.Pipe can interrupt the next deadline reset or the read.
				refused = errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, relay.ErrProtocol)
			}
			if !refused || got != (VisitBoot{}) || ctx.Err() != nil {
				t.Fatal(got, err)
			}
			select {
			case <-guest.Done():
			default:
				t.Fatal("failed guest link still open")
			}
		})
	}
}

func TestVisitLinkHandoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host, guest := visitLinks(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		for _, link := range []*relay.Link{host, guest} {
			if err := bootExchange(ctx, link, func() error { return nil }); err != nil {
				t.Fatal(err)
			}
		}
		<-ctx.Done()
		synctest.Wait()
		// Both endpoints must still support control traffic after launch.
		for _, pair := range [][2]*relay.Link{{host, guest}, {guest, host}} {
			if _, err := pair[0].Write([]byte{'K'}); err != nil {
				t.Fatal(err)
			}
			var ack [1]byte
			if _, err := io.ReadFull(pair[1], ack[:]); err != nil || ack[0] != 'K' {
				t.Fatal("lost lifecycle stream", err)
			}
		}
	})
}

func TestVisitLinkRefusal(t *testing.T) {
	for _, name := range []string{"stale", "no deadline", "already canceled", "wrong barrier", "cancel at barrier", "cancel partial boot"} {
		t.Run(name, func(t *testing.T) {
			store, start := visitStart(t)
			first := VisitBoot{Fresh: true, Control: [32]byte{7}}
			route := relay.Route{Project: start.Project, Generation: start.Generation, Service: 1}
			host, guest := visitRouteLinks(t, route)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if name == "cancel partial boot" {
				if _, err := host.Write([]byte{1}); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() {
					_, err := ReceiveVisitBoot(ctx, guest, route, first.Control)
					done <- err
				}()
				// A second write completes only after the guest reads the first byte.
				if _, err := host.Write([]byte{1}); err != nil {
					t.Fatal(err)
				}
				at := time.Now()
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) || time.Since(at) > 2*time.Second {
					t.Fatal(err)
				}
				return
			}
			deadline, _ := ctx.Deadline()
			if err := guest.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			switch name {
			case "stale":
				visitWake(t, store, start)
			case "no deadline":
				ctx = context.Background()
			case "already canceled":
				cancel()
			}
			done := make(chan error, 1)
			go func() {
				client, err := first.OpenClient(ctx, host, store, start)
				if client != nil {
					t.Error("client on failure")
				}
				done <- err
			}()
			var canceledAt time.Time
			switch name {
			case "wrong barrier", "cancel at barrier":
				if got, err := ReceiveVisitBoot(ctx, guest, route, first.Control); err != nil || got != first {
					t.Fatal(got, err)
				}
				if name == "wrong barrier" {
					if _, err := guest.Write([]byte{'X'}); err != nil {
						t.Fatal(err)
					}
				} else {
					canceledAt = time.Now()
					cancel()
				}
			default:
				var b [1]byte
				if n, err := guest.Read(b[:]); n != 0 || (!errors.Is(err, io.EOF) && !errors.Is(err, relay.ErrProtocol)) {
					t.Fatal("invalid launch sent data or failed to close", n, err)
				}
			}
			err := <-done
			if !canceledAt.IsZero() && (!errors.Is(err, context.Canceled) || time.Since(canceledAt) > 2*time.Second) {
				t.Fatal("expected prompt cancellation", err)
			}
			if err == nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("expected prompt refusal", err)
			}
			if name == "stale" && !errors.Is(err, recovery.ErrStale) {
				t.Fatal(err)
			}
			if name == "wrong barrier" && !errors.Is(err, relay.ErrProtocol) {
				t.Fatal(err)
			}
			select {
			case <-host.Done():
			default:
				t.Fatal("failed host link still open")
			}
		})
	}
}
