package relay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"
)

func TestStreamRoundTrip(t *testing.T) {
	for _, chunks := range []int{0, 1, MaxChunks} {
		h, g := pair(t)
		send := func(s *Stream) error {
			for i := range chunks {
				if err := s.Send(bytes.Repeat([]byte{byte(i)}, Limit)); err != nil {
					return err
				}
			}
			if chunks == MaxChunks && s.Send([]byte{1}) != ErrProtocol {
				return errors.New("accepted excess chunk")
			}
			if err := s.Finish(); err != nil {
				return err
			}
			if s.Finish() != ErrProtocol || s.Send([]byte{1}) != ErrProtocol {
				return errors.New("wrote after end")
			}
			return nil
		}
		receive := func(s *Stream) error {
			n := 0
			err := s.Receive(func(p []byte) error {
				if !bytes.Equal(p, bytes.Repeat([]byte{byte(n)}, Limit)) {
					return errors.New("wrong chunk")
				}
				n++
				return nil
			})
			if err != nil {
				return err
			}
			if n != chunks || s.Receive(func([]byte) error { return nil }) != ErrProtocol {
				return errors.New("unexpected end")
			}
			return nil
		}
		done := make(chan error, 1)
		go func() {
			done <- g.ServeExchange(t.Context(), 1, func(_ context.Context, probe []byte, s *Stream) error {
				if string(probe) != "hello" || s.Send([]byte{1}) != ErrProtocol {
					return ErrProtocol
				}
				if err := receive(s); err != nil {
					return err
				}
				return send(s)
			})
		}()
		if err := h.Exchange(t.Context(), 1, []byte("hello"), func(_ context.Context, s *Stream) error {
			if s.Send(nil) != ErrProtocol || s.Send(make([]byte, Limit+1)) != ErrProtocol {
				return ErrProtocol
			}
			if err := send(s); err != nil {
				return err
			}
			return receive(s)
		}); err != nil {
			t.Fatal(chunks, err)
		}
		if err := <-done; err != nil {
			t.Fatal(chunks, err)
		}
		if _, err := h.Call(t.Context(), 1, []byte("again")); err != ErrProtocol {
			t.Fatal("slot reused")
		}
	}
}

func TestStreamBackpressure(t *testing.T) {
	for _, upload := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			h, g := pair(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stalled := make(chan struct{})
			finished := make(chan error, 2)
			run := func(ctx context.Context, s *Stream) error {
				if !upload {
					if s.link == h {
						if err := s.Finish(); err != nil {
							return err
						}
					} else if err := s.Receive(func([]byte) error { return ErrProtocol }); err != nil {
						return err
					}
				}
				if (s.link == h) == upload {
					return s.Send([]byte("blocked"))
				}
				return s.Receive(func([]byte) error { close(stalled); <-ctx.Done(); return ctx.Err() })
			}
			go func() { finished <- h.Exchange(ctx, 1, []byte{1}, run) }()
			go func() {
				finished <- g.ServeExchange(t.Context(), 1, func(ctx context.Context, _ []byte, s *Stream) error { return run(ctx, s) })
			}()
			<-stalled
			synctest.Wait()
			if len(finished) != 0 {
				t.Fatal("sender advanced before consumption")
			}
			streamEcho(t, h, g)
			if _, err := h.Write([]byte{7}); err != nil {
				t.Fatal(err)
			}
			var b [1]byte
			if _, err := io.ReadFull(g, b[:]); err != nil || b[0] != 7 {
				t.Fatal("control blocked", err)
			}
			cancel()
			for range 2 {
				if err := <-finished; err != context.Canceled {
					t.Fatal(err)
				}
			}
			if h.life.Err() != nil || g.life.Err() != nil {
				t.Fatal("cancel closed the link")
			}
		})
	}
}

func TestStreamWireOrder(t *testing.T) {
	for _, kind := range []string{"unopened", "extra", "early ack", "bad end", "bad flag", "after end", "wrong mode", "after cancel", "duplicate open"} {
		t.Run(kind, func(t *testing.T) {
			h, g := pair(t)
			send := func(flag byte, b byte) {
				if err := h.send(t.Context(), flag|1, []byte{b}); err != nil {
					t.Fatal(err)
				}
			}
			if kind != "unopened" {
				send(openFrame, 1)
			}
			switch kind {
			case "extra":
				send(dataFrame, 1)
				send(dataFrame, 2)
			case "early ack":
				send(ackFrame, 0)
			case "bad end":
				send(endFrame, 1)
			case "bad flag":
				send(0x60, 0)
			case "after end":
				send(endFrame, 0)
				send(dataFrame, 1)
			case "wrong mode":
				send(0, 1)
			case "after cancel":
				send(cancelFlag, 0)
				send(dataFrame, 1)
			case "duplicate open":
				send(openFrame, 2)
			default:
				send(dataFrame, 1)
			}
			select {
			case <-g.life.Done():
				if !g.invalid.Load() {
					t.Fatal("bad frame accepted")
				}
			case <-time.After(time.Second):
				t.Fatal("link still open")
			}
		})
	}
}

func TestStreamTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := pair(t)
		err := h.Exchange(t.Context(), 1, []byte{1}, func(_ context.Context, s *Stream) error { return s.Send([]byte{1}) })
		if err != context.DeadlineExceeded {
			t.Fatal(err)
		}
		synctest.Wait()
		if g.calls[0].remote.Err() != context.Canceled {
			t.Fatal("guest still active")
		}
		echo(t, h, g, 2)
	})
}

func TestStreamRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := pair(t)
		rejected := errors.New("consumer rejected data")
		done := make(chan error, 1)
		go func() {
			done <- g.ServeExchange(t.Context(), 1, func(_ context.Context, _ []byte, s *Stream) error {
				if err := s.Receive(func([]byte) error { return ErrProtocol }); err != nil {
					return err
				}
				return s.Send([]byte("reject"))
			})
		}()
		err := h.Exchange(t.Context(), 1, []byte{1}, func(_ context.Context, s *Stream) error {
			if err := s.Finish(); err != nil {
				return err
			}
			return s.Receive(func([]byte) error { return rejected })
		})
		if err != rejected || <-done != context.Canceled {
			t.Fatal("refusal did not cancel sender", err)
		}
		echo(t, h, g, 2)
	})
}

func TestStreamCompletion(t *testing.T) {
	h, g := pair(t)
	if err := h.Exchange(t.Context(), 1, []byte{1}, func(context.Context, *Stream) error { return nil }); err != ErrProtocol {
		t.Fatal("incomplete stream", err)
	}
	echo(t, h, g, 2)
}

func TestStreamHostErrors(t *testing.T) {
	for _, kind := range []string{"disconnect sending", "disconnect receiving", "data during upload", "ack during response", "ordinary reply", "guest open", "second end", "unsolicited"} {
		t.Run(kind, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h, g := pair(t)
				send := func(flag byte) {
					if err := g.send(t.Context(), flag|1, []byte{0}); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "unsolicited" || kind == "second end" {
					if kind == "second end" {
						h.calls[0].flow.active.Store(true)
						h.calls[0].flow.expect.Store(wantBody)
						send(endFrame)
					}
					send(endFrame)
					synctest.Wait()
					if !h.invalid.Load() {
						t.Fatal("unexpected end accepted")
					}
					return
				}
				result := make(chan error, 1)
				go func() {
					result <- h.Exchange(t.Context(), 1, []byte("probe"), func(_ context.Context, s *Stream) error {
						if kind == "disconnect sending" || kind == "data during upload" {
							return s.Send([]byte("body"))
						}
						if err := s.Finish(); err != nil {
							return err
						}
						return s.Receive(func([]byte) error { return nil })
					})
				}()
				synctest.Wait()
				want := ErrProtocol
				switch kind {
				case "disconnect sending", "disconnect receiving":
					g.Close()
					want = io.ErrClosedPipe
				case "data during upload":
					send(dataFrame)
				case "ack during response":
					send(ackFrame)
				case "ordinary reply":
					send(0)
				case "guest open":
					send(openFrame)
				}
				if err := <-result; err != want {
					t.Fatalf("got %v, want %v", err, want)
				}
			})
		})
	}
}

func TestStreamModeMismatch(t *testing.T) {
	h, g := pair(t)
	if err := h.send(t.Context(), 1, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := g.ServeExchange(t.Context(), 1, func(context.Context, []byte, *Stream) error { t.Fatal("stream invoked"); return nil }); err != ErrProtocol {
		t.Fatal(err)
	}
	if err := h.send(t.Context(), openFrame|2, []byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := g.Respond(t.Context(), 2, func(context.Context, []byte) ([]byte, error) { t.Fatal("call invoked"); return nil, nil }); err != ErrProtocol {
		t.Fatal(err)
	}
}

func TestStreamReceiveLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := pair(t)
		done := make(chan error, 1)
		count := 0
		go func() {
			done <- h.Exchange(t.Context(), 1, []byte{1}, func(_ context.Context, s *Stream) error {
				if err := s.Finish(); err != nil {
					return err
				}
				return s.Receive(func([]byte) error { count++; return nil })
			})
		}()
		synctest.Wait()
		f := &g.calls[0].flow
		if p := <-f.next; p != nil {
			t.Fatal("missing end")
		}
		for i := range MaxChunks + 1 {
			if err := g.send(t.Context(), dataFrame|1, []byte{1}); err != nil {
				t.Fatal(err)
			}
			if i < MaxChunks {
				<-f.next
			}
		}
		if err := <-done; err != ErrProtocol || count != MaxChunks {
			t.Fatal(count, err)
		}
		echo(t, h, g, 2)
	})
}

func streamEcho(t *testing.T, h, g *Link) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- g.ServeExchange(t.Context(), 2, func(_ context.Context, _ []byte, s *Stream) error {
			var body []byte
			if err := s.Receive(func(p []byte) error { body = p; return nil }); err != nil {
				return err
			}
			if err := s.Send(body); err != nil {
				return err
			}
			return s.Finish()
		})
	}()
	var got string
	err := h.Exchange(t.Context(), 2, []byte{1}, func(_ context.Context, s *Stream) error {
		if err := s.Send([]byte("peer")); err != nil {
			return err
		}
		if err := s.Finish(); err != nil {
			return err
		}
		return s.Receive(func(p []byte) error { got += string(p); return nil })
	})
	if err != nil || got != "peer" {
		t.Fatal(got, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
