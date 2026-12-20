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
