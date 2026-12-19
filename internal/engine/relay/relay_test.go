package relay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
)

var route = Route{Project: [32]byte{1}, Generation: 7, Service: 1}

func link(t *testing.T, c net.Conn, role Role, r Route, k Key) *Link {
	t.Helper()
	l, err := Open(c, role, r, k)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l
}

func pair(t *testing.T) (*Link, *Link) {
	a, b := net.Pipe()
	k := NewKey()
	return link(t, a, Host, route, k), link(t, b, Guest, route, k)
}

func TestControlDuringCalls(t *testing.T) {
	h, g := pair(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	key := control.NewKey()
	done := make(chan error, 1)
	go func() {
		done <- control.Serve(ctx, g, key, func() control.Status { return control.Status{Running: 2} })
	}()
	client, err := control.Connect(ctx, h, key)
	if err != nil {
		t.Fatal(err)
	}
	// Leave one request completely unread.
	first := make(chan error, 1)
	go func() { _, err := h.Call(ctx, 1, []byte("first")); first <- err }()
	select {
	case <-g.calls[0].in: // put it back to simulate a full slot
		g.calls[0].in <- []byte("first")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	second := make(chan error, 1)
	go func() {
		second <- g.Respond(ctx, 2, func(_ context.Context, p []byte) ([]byte, error) { return p, nil })
	}()
	payload := bytes.Repeat([]byte{3}, Limit)
	got, err := h.Call(ctx, 2, payload)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatal("wrong reply", err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if _, err := h.Call(ctx, 2, payload); err != ErrProtocol {
		t.Fatal("repeated call", err)
	}
	if status, err := client.Status(ctx); err != nil || status.Running != 2 {
		t.Fatal(status, err)
	}
	if err := client.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := <-first; err == nil {
		t.Fatal("unexpected response")
	}
}

func TestCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := pair(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() { _, err := h.Call(ctx, 1, []byte{1}); result <- err }()
		err := g.Respond(t.Context(), 1, func(handler context.Context, p []byte) ([]byte, error) {
			cancel()
			if err := <-result; !errors.Is(err, context.Canceled) {
				t.Error(err)
			}
			<-handler.Done()
			if handler.Err() != context.Canceled {
				t.Error("request still active until deadline", handler.Err())
			}
			return p, nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatal("late response sent", err)
		}
		if _, err := h.Call(t.Context(), 1, []byte{2}); err != ErrProtocol {
			t.Fatal("slot reused")
		}
		if _, err := g.Write([]byte{7}); err != nil {
			t.Fatal(err)
		}
		var b [1]byte
		if _, err := io.ReadFull(h, b[:]); err != nil || b[0] != 7 {
			t.Fatal("late reply leaked into control", err)
		}
		echo(t, h, g, 2)
	})
}

func TestReject(t *testing.T) {
	for _, kind := range []string{"key", "direction", "generation", "project", "service", "unsolicited", "duplicate", "unknown", "tamper", "replay", "partial"} {
		t.Run(kind, func(t *testing.T) {
			a, b := net.Pipe()
			defer a.Close()
			k := NewKey()
			r := route
			switch kind {
			case "project":
				r.Project[0]++
			case "service":
				r.Service++
			case "generation":
				r.Generation++
			}
			l := link(t, b, Host, r, k)
			sender := Guest
			if kind == "direction" {
				sender = Host
			}
			encoder := &Link{aead: l.aead, route: route}
			if kind == "key" {
				x, y := net.Pipe()
				defer y.Close()
				encoder = link(t, x, Guest, route, NewKey())
			}
			var plain [2 + Limit]byte
			plain[0], plain[1] = 1, 1
			if kind == "unknown" {
				plain[0] = 3
			}
			if kind != "unsolicited" {
				l.calls[0].sent.Store(true)
			}
			seal := func(seq uint64) []byte { return encoder.aead.Seal(nil, nil, plain[:], encoder.binding(sender, seq)) }
			p := seal(1)
			if kind == "tamper" {
				p[5]++
			}
			if kind == "partial" {
				p = p[:5]
			}
			if _, err := a.Write(p); err != nil {
				t.Fatal(err)
			}
			if kind == "partial" {
				a.Close()
			}
			if kind == "duplicate" || kind == "replay" {
				if kind == "duplicate" {
					p = seal(2)
				}
				if _, err := a.Write(p); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-l.life.Done():
			case <-time.After(time.Second):
				t.Fatal("bad packet accepted")
			}
			if _, err := l.Read(make([]byte, 1)); err != ErrProtocol {
				t.Fatal("expected protocol failure", err)
			}
		})
	}
}

func TestBounds(t *testing.T) {
	h, g := pair(t)
	for _, p := range [][]byte{nil, make([]byte, Limit+1)} {
		if _, err := h.Write(p); err != ErrProtocol {
			t.Fatal("invalid length")
		}
	}
	for _, id := range []byte{0, 3, 255} {
		if _, err := h.Call(t.Context(), id, []byte{1}); err != ErrProtocol {
			t.Fatal("invalid slot")
		}
	}
	if _, err := g.Call(t.Context(), 1, []byte{1}); err != ErrProtocol {
		t.Fatal("wrong direction")
	}
	if _, err := Open(h.wire, Host, route, [32]byte{}); err != ErrProtocol {
		t.Fatal("zero key")
	}
}

func TestTimeouts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := net.Pipe()
		defer a.Close()
		l := link(t, b, Guest, route, NewKey())
		if _, err := a.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(timeout + time.Second)
		synctest.Wait()
		if l.life.Err() == nil {
			t.Fatal("partial frame still open")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		a, b := net.Pipe()
		defer a.Close()
		l := link(t, b, Host, route, NewKey())
		if _, err := l.Call(t.Context(), 1, []byte("blocked")); !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, io.ErrClosedPipe) {
			var e net.Error
			if !errors.As(err, &e) || !e.Timeout() {
				t.Fatal(err)
			}
		}
		if l.life.Err() == nil {
			t.Fatal("write stalled")
		}
	})
}

func TestLateCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := pair(t)
		done := make(chan error, 1)
		go func() {
			done <- g.Respond(t.Context(), 1, func(_ context.Context, p []byte) ([]byte, error) { return p, nil })
		}()
		time.Sleep(2 * timeout)
		got, err := h.Call(t.Context(), 1, []byte("later"))
		if err != nil || string(got) != "later" {
			t.Fatal("lost idle slot", err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}

func TestAdmission(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	for _, r := range []Route{{Service: 1, Generation: 1}, {Project: route.Project, Generation: 1}, {Project: route.Project, Service: 1}} {
		if _, err := Open(a, Guest, r, NewKey()); err != ErrProtocol {
			t.Fatal("invalid route", err)
		}
	}
	if _, err := Open(a, 0, route, NewKey()); err != ErrProtocol {
		t.Fatal("invalid role", err)
	}
}

func TestRaceForSlot(t *testing.T) {
	h, g := pair(t)
	done := make(chan error, 1)
	go func() {
		done <- g.Respond(t.Context(), 1, func(_ context.Context, p []byte) ([]byte, error) { return p, nil })
	}()
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := h.Call(t.Context(), 1, []byte{1}); results <- err }()
	}
	a, b := <-results, <-results
	if !((a == nil && b == ErrProtocol) || (b == nil && a == ErrProtocol)) {
		t.Fatal(a, b)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestClose(t *testing.T) {
	h, g := pair(t)
	done := make(chan error, 1)
	go func() { _, err := h.Call(t.Context(), 1, []byte{1}); done <- err }()
	select {
	case <-g.calls[0].in:
	case <-time.After(time.Second):
		t.Fatal("missing call")
	}
	g.Close()
	if err := <-done; err != io.ErrClosedPipe {
		t.Fatal(err)
	}
	if _, err := g.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal(err)
	}
}

func TestControlLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := pair(t)
		if _, err := h.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(timeout + time.Second)
		synctest.Wait()
		if g.life.Err() == nil {
			t.Fatal("stalled reader still open")
		}
	})
	synctest.Test(t, func(t *testing.T) {
		a, b := net.Pipe()
		defer a.Close()
		l := link(t, b, Host, route, NewKey())
		deadline := time.Now().Add(time.Millisecond)
		if err := l.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		if _, err := l.Write([]byte{1}); err == nil || time.Now().After(deadline) {
			t.Fatal("missed control deadline", err)
		}
	})
	h, _ := pair(t)
	h.sequence = maxSequence
	if _, err := h.Write([]byte{1}); err != ErrProtocol {
		t.Fatal("key limit", err)
	}
}

func echo(t *testing.T, h, g *Link, id byte) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- g.Respond(t.Context(), id, func(_ context.Context, b []byte) ([]byte, error) { return b, nil })
	}()
	reply, err := h.Call(t.Context(), id, []byte("peer"))
	if err != nil || string(reply) != "peer" {
		t.Fatal("lost peer", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCancelBeforeHandler(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := pair(t)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := h.Call(ctx, 2, []byte("request")); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		synctest.Wait()
		err := g.Respond(t.Context(), 2, func(context.Context, []byte) ([]byte, error) { t.Fatal("ran after cancellation"); return nil, nil })
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		echo(t, h, g, 1)
	})
}

func TestMalformedCancel(t *testing.T) {
	for _, kind := range []string{"direction", "early", "duplicate", "length", "payload", "slot", "zero"} {
		t.Run(kind, func(t *testing.T) {
			h, g := pair(t)
			if kind == "direction" {
				h, g = g, h
				g.calls[0].sent.Store(true)
			}
			if kind != "early" {
				if err := h.send(t.Context(), 1, []byte("call")); err != nil {
					t.Fatal(err)
				}
			}
			id, p := byte(1), []byte{0}
			switch kind {
			case "length":
				p = []byte{0, 0}
			case "payload":
				p[0] = 1
			case "slot":
				id = 3
			case "zero":
				id = 0
			case "duplicate":
				if err := h.send(t.Context(), id|cancelFlag, p); err != nil {
					t.Fatal(err)
				}
			}
			if err := h.send(t.Context(), id|cancelFlag, p); err != nil {
				t.Fatal(err)
			}
			select {
			case <-g.life.Done():
				if !g.invalid.Load() {
					t.Fatal("malformed cancellation accepted")
				}
			case <-time.After(time.Second):
				t.Fatal("link still open")
			}
		})
	}
}

func TestCancelDuringWrite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, b := net.Pipe()
		key := NewKey()
		h := link(t, a, Host, route, key)
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() { _, err := h.Call(ctx, 1, []byte("call")); result <- err }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		g := link(t, b, Guest, route, key)
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		synctest.Wait()
		if g.calls[0].remote.Err() != context.Canceled {
			t.Fatal("missing cancellation")
		}
		echo(t, h, g, 2)
	})
}

func TestCancelWriterBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := pair(t)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { _, err := h.Call(ctx, 1, []byte{1}); done <- err }()
		<-g.calls[0].in
		// Simulate other writers owning the wire throughout the notification budget.
		h.writer <- struct{}{}
		cancel()
		if err := <-done; err != context.Canceled {
			t.Fatal(err)
		}
		time.Sleep(timeout + time.Second)
		synctest.Wait()
		<-h.writer
		if h.life.Err() != nil || g.calls[0].remote.Err() != nil {
			t.Fatal("busy writer retired the link")
		}
		echo(t, h, g, 2)
	})
}

func TestCancelWithLivePeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := pair(t)
		started, release := make(chan struct{}), make(chan struct{})
		done := make(chan error, 2)
		go func() {
			done <- g.Respond(t.Context(), 2, func(ctx context.Context, p []byte) ([]byte, error) {
				close(started)
				<-release
				return p, ctx.Err()
			})
		}()
		go func() {
			p, err := h.Call(t.Context(), 2, []byte("peer"))
			if err == nil && string(p) != "peer" {
				err = ErrProtocol
			}
			done <- err
		}()
		<-started
		ctx, cancel := context.WithCancel(t.Context())
		first := make(chan error, 1)
		go func() { _, err := h.Call(ctx, 1, []byte{1}); first <- err }()
		<-g.calls[0].in
		cancel()
		if err := <-first; err != context.Canceled {
			t.Fatal(err)
		}
		<-g.calls[0].remote.Done()
		// A reply already on its way can cross the cancellation.
		if err := g.send(t.Context(), 1, []byte("late")); err != nil {
			t.Fatal(err)
		}
		if _, err := h.Call(t.Context(), 1, []byte{2}); err != ErrProtocol {
			t.Fatal("slot reused", err)
		}
		for _, ends := range [][2]*Link{{h, g}, {g, h}} {
			if _, err := ends[0].Write([]byte{9}); err != nil {
				t.Fatal(err)
			}
			var b [1]byte
			if _, err := io.ReadFull(ends[1], b[:]); err != nil || b[0] != 9 {
				t.Fatal("control disrupted", err)
			}
		}
		close(release)
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
	})
}
