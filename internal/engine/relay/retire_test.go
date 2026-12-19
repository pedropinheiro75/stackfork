package relay

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// Observe the timer state at the point where the pipe can no longer
// accept deadline changes. Measuring heap size in a unit test is flaky.
type trackedPipe struct {
	net.Conn
	read, write time.Time
}

func (p *trackedPipe) SetReadDeadline(d time.Time) error {
	if err := p.Conn.SetReadDeadline(d); err != nil {
		return err
	}
	p.read = d
	return nil
}

func (p *trackedPipe) SetWriteDeadline(d time.Time) error {
	if err := p.Conn.SetWriteDeadline(d); err != nil {
		return err
	}
	p.write = d
	return nil
}

func TestCloseClearsPipeTimers(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	r, w := net.Pipe()
	control, feed := &trackedPipe{Conn: r}, &trackedPipe{Conn: w}
	life, cancel := context.WithCancel(t.Context())
	l := &Link{control: control, feed: feed, wire: a, life: life, cancel: cancel}
	deadline := time.Now().Add(time.Minute)
	if err := l.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := feed.SetWriteDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	l.Close()
	if !control.read.IsZero() || !feed.write.IsZero() {
		t.Fatal("closed with an active pipe timer")
	}
	if err := l.SetDeadline(deadline); err != io.ErrClosedPipe {
		t.Fatal("rearmed after close", err)
	}
	if _, err := l.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal(err)
	}
}

func TestConcurrentPipeRetirement(t *testing.T) {
	h, g := pair(t)
	// Deliver an initial byte to ensure the reader has armed the feed.
	if _, err := g.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(h, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	var tasks sync.WaitGroup
	tasks.Go(func() {
		for range 100 {
			if h.SetDeadline(time.Now().Add(time.Second)) != nil {
				return
			}
		}
	})
	tasks.Go(func() {
		for range 100 {
			if _, err := g.Write([]byte{1}); err != nil {
				return
			}
		}
	})
	tasks.Go(func() {
		var b [1]byte
		for {
			if _, err := h.Read(b[:]); err != nil {
				return
			}
		}
	})
	tasks.Go(func() { h.Close() })
	tasks.Wait()
	if err := h.SetDeadline(time.Now().Add(time.Second)); err != io.ErrClosedPipe {
		t.Fatal(err)
	}
}
