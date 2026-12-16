package control

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	host, guest := net.Pipe()
	key := NewKey()
	want := Status{Running: 5, MemoryBytes: 1 << 34}
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, guest, key, func() Status { return want }) }()
	client, err := Connect(ctx, host, key)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			if got, err := client.Status(ctx); err != nil || got != want {
				t.Errorf("status=%v err=%v", got, err)
			}
		})
	}
	wg.Wait()
	if err := client.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := client.Status(ctx); err == nil {
		t.Fatal("accepted command after shutdown")
	}
}

func TestWrongBootKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	host, guest := net.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- Serve(ctx, guest, NewKey(), func() Status { t.Error("unauthenticated command"); return Status{} })
	}()
	if _, err := Connect(ctx, host, NewKey()); err == nil {
		t.Fatal("accepted wrong key")
	}
	if err := <-done; !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
}

func TestMessageValidation(t *testing.T) {
	for _, tc := range []struct {
		name             string
		seq              uint64
		dir, op          byte
		truncate, tamper bool
	}{
		{"replay", 1, request, status, false, false},
		{"reflection", 2, response, status, false, false},
		{"unsupported", 2, request, 33, false, false},
		{"truncated", 2, request, status, true, false},
		{"changed", 2, request, status, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := net.Pipe()
			defer b.Close()
			key := NewKey()
			s := session{conn: b, key: key, sequence: 2}
			go func() {
				defer a.Close()
				if tc.truncate {
					a.Write([]byte{1})
					return
				}
				if tc.tamper {
					a.Write(make([]byte, frameSize+32))
					return
				}
				from := session{conn: a, key: key, sequence: tc.seq}
				from.write(tc.dir, tc.op, Status{})
			}()
			_, _, err := s.read(request)
			if tc.truncate {
				if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrProtocol) {
				t.Fatal(err)
			}
		})
	}
}

func TestCancelledHandshake(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	ctx, cancel := context.WithCancel(t.Context())
	go func() { var challenge Key; io.ReadFull(b, challenge[:]); cancel() }()
	if _, err := Connect(ctx, a, NewKey()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestDisconnectDoesNotAuthorizeShutdown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	a, b := net.Pipe()
	key := NewKey()
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, b, key, func() Status { return Status{} }) }()
	c, err := Connect(ctx, a, key)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if err := <-done; err == nil {
		t.Fatal("EOF counted as shutdown")
	}
}

// Pipe deadlines use the virtual clock in the test bubble. No production
// timeout override or ten-second wait is needed.
func TestDeadlines(t *testing.T) {
	for _, stage := range []string{"handshake", "first request", "partial frame"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				host, guest := net.Pipe()
				defer host.Close()
				key := NewKey()
				done := make(chan error, 1)
				go func() { done <- Serve(t.Context(), guest, key, func() Status { return Status{} }) }()
				s := session{conn: host}
				if stage != "handshake" {
					if err := s.handshake(t.Context(), key, true); err != nil {
						t.Fatal(err)
					}
				}
				if stage == "partial frame" {
					s.sequence = 1
					if err := s.write(request, status, Status{}); err != nil {
						t.Fatal(err)
					}
					if _, _, err := s.read(response); err != nil {
						t.Fatal(err)
					}
					if err := host.SetDeadline(time.Time{}); err != nil {
						t.Fatal(err)
					}
					time.Sleep(2 * maxWait)
					if _, err := host.Write([]byte{version}); err != nil {
						t.Fatal(err)
					}
				}
				select {
				case err := <-done:
					if !errors.Is(err, os.ErrDeadlineExceeded) {
						t.Fatalf("expected timeout, got %v", err)
					}
				case <-time.After(maxWait + time.Second):
					t.Fatal("guest did not close a stalled exchange")
				}
			})
		})
	}
}
