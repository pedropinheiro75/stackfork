//go:build unix

package guest

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func probePair(t *testing.T) (*Probe, *os.File, *os.File) {
	t.Helper()
	in, send, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close(); send.Close() })
	out, reply, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { out.Close(); reply.Close() })
	if err := in.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return &Probe{request: send, response: out}, in, reply
}

func TestProbeFrames(t *testing.T) {
	token := strings.Repeat("ab", 16)
	good := "api:" + token
	for _, body := range []string{good, "", good[:35], good + "x", good + ":" + token, "api:" + strings.Repeat("cd", 16)} {
		p, in, reply := probePair(t)
		if _, err := io.WriteString(reply, body); err != nil {
			t.Fatal(err)
		}
		if err := reply.Close(); err != nil {
			t.Fatal(err)
		}
		got, err := p.Exchange(t.Context(), token)
		if body == good {
			if err != nil || string(got) != good {
				t.Fatal(string(got), err)
			}
		} else if err == nil || len(got) != 0 {
			t.Fatal("accepted invalid job reply")
		}
		sent, err := io.ReadAll(in)
		if err != nil || string(sent) != token {
			t.Fatal(string(sent), err)
		}
		if _, err := p.Exchange(t.Context(), token); !errors.Is(err, os.ErrClosed) {
			t.Fatal("reused job", err)
		}
	}
	for _, bad := range []string{"", token + "0", strings.Repeat("z", 32)} {
		p, in, _ := probePair(t)
		if _, err := p.Exchange(t.Context(), bad); !errors.Is(err, os.ErrInvalid) {
			t.Fatal(err)
		}
		if b, err := io.ReadAll(in); err != nil || len(b) != 0 {
			t.Fatal("sent invalid token", err)
		}
	}
}

func TestProbeCancellation(t *testing.T) {
	p, in, _ := probePair(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := p.Exchange(ctx, strings.Repeat("0", 32)); result <- err }()
	if b, err := io.ReadAll(in); err != nil || len(b) != 32 {
		t.Fatal("missing request", err)
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, os.ErrClosed) {
			t.Fatal("expected interrupted pipe", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled exchange stuck")
	}
}

func TestPreviousValueReply(t *testing.T) {
	token, previous := strings.Repeat("ab", 16), strings.Repeat("cd", 16)
	good := "api:" + token + ":" + previous
	for _, body := range []string{good, "api:" + token, good[:len(good)-1], good + "0", "api:" + previous + ":" + token, "api:" + token + "-" + previous, good[:len(good)-1] + "z"} {
		p, _, reply := probePair(t)
		p.previous = true
		if _, err := io.WriteString(reply, body); err != nil {
			t.Fatal(err)
		}
		if err := reply.Close(); err != nil {
			t.Fatal(err)
		}
		got, err := p.Exchange(t.Context(), token)
		if body == good {
			if err != nil || string(got) != good {
				t.Fatal("missing prior API value", err)
			}
		} else if err == nil || len(got) != 0 {
			t.Fatal("accepted invalid prior API value")
		}
	}
}

func TestRestoredProbe(t *testing.T) {
	token, next := strings.Repeat("ab", 16), strings.Repeat("cd", 16)
	for _, second := range []string{next, token, ""} {
		p, in, reply := probePair(t)
		p.previous, p.more = true, 1
		for i, request := range []string{token, next} {
			echoed := token
			if i == 1 {
				echoed = second
			}
			body := "api:" + echoed + ":" + token
			if _, err := io.WriteString(reply, body); err != nil {
				t.Fatal(err)
			}
			if i == 1 {
				if err := reply.Close(); err != nil {
					t.Fatal(err)
				}
			}
			got, err := p.Exchange(t.Context(), request)
			if echoed == request {
				if err != nil || string(got) != body {
					t.Fatal("wrong response", err)
				}
			} else if err == nil {
				t.Fatal("accepted stale or short response")
			}
		}
		if _, err := p.Exchange(t.Context(), next); err != os.ErrClosed {
			t.Fatal("reused final frame", err)
		}
		if got, err := io.ReadAll(in); err != nil || string(got) != token+next {
			t.Fatal("wrong request stream", err)
		}
	}
}

func TestRestoredProbeCancellation(t *testing.T) {
	p, in, _ := probePair(t)
	p.previous, p.more = true, RestoredReads-1
	token := strings.Repeat("1", 32)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := p.Exchange(ctx, token); done <- err }()
	if _, err := io.ReadFull(in, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exchange(t.Context(), token); err != os.ErrClosed {
		t.Fatal("overlap", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if _, err := p.Exchange(t.Context(), token); err != os.ErrClosed {
		t.Fatal("reused cancelled pipes", err)
	}
}

func TestPeerProbe(t *testing.T) {
	token := strings.Repeat("ce", 16)
	p, in, out := probePair(t)
	p.peer, p.more = true, PeerReads-1
	for i := range PeerReads {
		body := "peer:" + token
		if _, err := io.WriteString(out, body); err != nil {
			t.Fatal(err)
		}
		if i == PeerReads-1 {
			if err := out.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := p.Exchange(t.Context(), token); err != nil || string(got) != body {
			t.Fatal("peer response", i, err)
		}
	}
	if _, err := p.Exchange(t.Context(), token); err != os.ErrClosed {
		t.Fatal("reused peer after its final reply", err)
	}
	if data, err := io.ReadAll(in); err != nil || string(data) != strings.Repeat(token, PeerReads) {
		t.Fatal("wrong peer request stream", err)
	}
	for _, peer := range []bool{false, true} {
		p, _, out := probePair(t)
		p.peer = peer
		prefix := "peer:"
		if peer {
			prefix = "api:"
		}
		if _, err := io.WriteString(out, prefix+token); err != nil {
			t.Fatal(err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
		if got, err := p.Exchange(t.Context(), token); err == nil || len(got) != 0 {
			t.Fatal("accepted a crossed response")
		}
	}
}
