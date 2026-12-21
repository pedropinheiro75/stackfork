package relay

import (
	"context"
	"errors"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

func seriesPair(t *testing.T) (*Link, *Link) {
	a, b := net.Pipe()
	k := NewKey()
	h, err := OpenSeries(a, Host, route, k)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	g, err := OpenSeries(b, Guest, route, k)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	return h, g
}

func TestSeries(t *testing.T) {
	h, g := seriesPair(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	echo := func(_ context.Context, p []byte) ([]byte, error) { return p, nil }
	done := make(chan error, 1)
	for i := range SeriesLimit {
		go func() { done <- g.Respond(ctx, 2, echo) }()
		got, err := h.Call(ctx, 2, []byte{byte(i)})
		if err != nil || len(got) != 1 || got[0] != byte(i) {
			t.Fatal(i, got, err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.Call(ctx, 2, []byte{1}); err != ErrProtocol {
		t.Fatal("excess request", err)
	}
	if err := g.Respond(ctx, 2, echo); err != ErrProtocol {
		t.Fatal("excess handler", err)
	}
	go func() { done <- g.Respond(ctx, 1, echo) }()
	if _, err := h.Call(ctx, 1, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := h.Call(ctx, 1, []byte{1}); err != ErrProtocol {
		t.Fatal("slot one reused", err)
	}
}

func TestSeriesCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := seriesPair(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() { _, err := h.Call(ctx, 2, []byte{1}); done <- err }()
		err := g.Respond(t.Context(), 2, func(call context.Context, p []byte) ([]byte, error) {
			if _, err := h.Call(ctx, 2, p); err != ErrProtocol {
				t.Fatal("overlap", err)
			}
			cancel()
			<-call.Done()
			return nil, call.Err()
		})
		if err != context.Canceled || <-done != context.Canceled {
			t.Fatal("not cancelled", err)
		}
		if _, err := h.Call(t.Context(), 2, []byte{1}); err != ErrProtocol {
			t.Fatal("cancelled slot reused", err)
		}
		go func() { _, err := h.Write([]byte{7}); done <- err }()
		var b [1]byte
		if n, err := g.Read(b[:]); n != 1 || err != nil || b[0] != 7 || <-done != nil {
			t.Fatal("control lost", err)
		}
	})
}

func TestSeriesFrames(t *testing.T) {
	for _, bad := range []struct {
		id   byte
		data []byte
	}{
		{2, []byte{1}}, {openFrame | 2, []byte{1}}, {2 | cancelFlag, []byte{0}},
		{seriesFrame, []byte{1}}, {seriesFrame, []byte{2, 0}}, {seriesFrame, []byte{1, 0}},
	} {
		h, g := seriesPair(t)
		if bad.id == seriesFrame && len(bad.data) == 2 && bad.data[0] == 1 {
			if err := h.send(t.Context(), seriesFrame, bad.data); err != nil {
				t.Fatal(err)
			}
		}
		if err := h.send(t.Context(), bad.id, bad.data); err != nil {
			t.Fatal(err)
		}
		if _, err := g.Read(make([]byte, 1)); !errors.Is(err, ErrProtocol) {
			t.Fatal("accepted bad frame", bad, err)
		}
	}
	h, g := seriesPair(t)
	if err := g.send(t.Context(), seriesFrame, []byte{1, 0}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Read(make([]byte, 1)); err != ErrProtocol {
		t.Fatal("unsolicited reply", err)
	}
}

func TestSeriesBinding(t *testing.T) {
	for _, mismatch := range []bool{true, false} {
		a, b := net.Pipe()
		k := NewKey()
		h, err := OpenSeries(a, Host, route, k)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		guest := Open
		other := route
		if mismatch {
			other.Generation++
			guest = OpenSeries
		}
		g, err := guest(b, Guest, other, k)
		if err != nil {
			t.Fatal(err)
		}
		defer g.Close()
		if _, err := h.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		if _, err := g.Read(make([]byte, 1)); err != ErrProtocol {
			t.Fatal("wrong binding", err)
		}
	}
}

func TestSeriesTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := seriesPair(t)
		done := make(chan error, 1)
		go func() { _, err := h.Call(t.Context(), 2, []byte{1}); done <- err }()
		<-g.calls[1].in
		if err := <-done; err != context.DeadlineExceeded {
			t.Fatal("timeout", err)
		}
		if err := g.send(t.Context(), seriesFrame, []byte{1, 2}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.Call(t.Context(), 2, []byte{3}); err != ErrProtocol {
			t.Fatal("late reply reused", err)
		}
		go func() {
			done <- g.Respond(t.Context(), 1, func(_ context.Context, p []byte) ([]byte, error) { return p, nil })
		}()
		if got, err := h.Call(t.Context(), 1, []byte{4}); err != nil || len(got) != 1 || got[0] != 4 || <-done != nil {
			t.Fatal("lost first slot", err)
		}
	})
}

func TestSeriesLimits(t *testing.T) {
	for _, size := range []int{0, Limit - 1, Limit} {
		h, g := seriesPair(t)
		if err := h.Exchange(t.Context(), 2, []byte{1}, func(context.Context, *Stream) error { return nil }); err != ErrProtocol {
			t.Fatal("stream accepted", err)
		}
		if size == Limit-1 {
			done := make(chan error, 1)
			go func() {
				done <- g.Respond(t.Context(), 2, func(_ context.Context, p []byte) ([]byte, error) { return p, nil })
			}()
			if got, err := h.Call(t.Context(), 2, make([]byte, size)); err != nil || len(got) != size || <-done != nil {
				t.Fatal("maximum payload", err)
			}
		} else if _, err := h.Call(t.Context(), 2, make([]byte, size)); err != ErrProtocol {
			t.Fatal("invalid length", size, err)
		}
	}
}
