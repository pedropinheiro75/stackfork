//go:build unix

package guest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
)

const statusNonce = "0123456789abcdef0123456789abcdef"
const statusRecord = "01011a2b3c4d5e6f0000008000000000"

func statusPair(t *testing.T, op StatusOperation) (*Probe, *os.File, *os.File) {
	t.Helper()
	p, in, out := probePair(t)
	r, err := buildstatus.ParseRecord(statusRecord)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewStatusProbe(p.request, p.response, op, r)
	if err != nil {
		t.Fatal(err)
	}
	return s, in, out
}

func TestStatusSuccess(t *testing.T) {
	r, err := buildstatus.ParseRecord(statusRecord)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []StatusOperation{StatusChallenge, StatusCreate, StatusRead, StatusSeries} {
		p, in, out := statusPair(t, op)
		count := 1
		if op == StatusSeries {
			count = RestoredReads
		}
		var requests strings.Builder
		for i := range count {
			token := fmt.Sprintf("%032x", i+1)
			if op == StatusCreate {
				token = statusRecord
			}
			requests.WriteString(token)
			want := "status:" + token
			if op != StatusChallenge {
				frame, err := buildstatus.Reply(token, r)
				if err != nil {
					t.Fatal(err)
				}
				want = string(frame)
			}
			if _, err := out.WriteString(want); err != nil {
				t.Fatal(err)
			}
			if i == count-1 {
				out.Close()
			}
			if got, err := p.Exchange(t.Context(), token); err != nil || string(got) != want {
				t.Fatal("failed status exchange", op, i, err)
			}
		}
		if _, err := p.Exchange(t.Context(), statusNonce); err != os.ErrClosed {
			t.Fatal("reused status probe", op, err)
		}
		if got, err := io.ReadAll(in); err != nil || string(got) != requests.String() {
			t.Fatal("unexpected status requests", op, err)
		}
	}
}

func TestStatusInputs(t *testing.T) {
	p, _, _ := probePair(t)
	r, err := buildstatus.ParseRecord(statusRecord)
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]*os.File{{nil, p.response}, {p.request, nil}, {p.request, p.request}} {
		if s, err := NewStatusProbe(pair[0], pair[1], StatusRead, r); err != os.ErrInvalid || s != nil {
			t.Fatal("accepted invalid status pipes")
		}
	}
	for _, op := range []StatusOperation{0, 255} {
		if s, err := NewStatusProbe(p.request, p.response, op, r); err == nil || s != nil {
			t.Fatal("accepted invalid operation", op)
		}
	}
	for _, op := range []StatusOperation{StatusCreate, StatusRead, StatusSeries} {
		if s, err := NewStatusProbe(p.request, p.response, op, buildstatus.Record{}); err == nil || s != nil {
			t.Fatal("accepted invalid record", op)
		}
	}
	for _, tc := range []struct {
		op      StatusOperation
		request string
	}{
		{StatusChallenge, strings.ToUpper(statusNonce)},
		{StatusRead, strings.ToUpper(statusNonce)},
		{StatusSeries, strings.ToUpper(statusNonce)},
		{StatusCreate, "01021a2b3c4d5e6f0000008000000000"},
	} {
		s, in, out := statusPair(t, tc.op)
		out.Close()
		if got, err := s.Exchange(t.Context(), tc.request); err == nil || got != nil {
			t.Fatal("accepted invalid request", tc.op)
		}
		if sent, err := io.ReadAll(in); err != nil || len(sent) != 0 {
			t.Fatal("sent invalid request", tc.op, err)
		}
	}
}

func TestStatusFrames(t *testing.T) {
	frame := `{"request":"` + statusNonce + `","revision":"1a2b3c4d5e6f","build":128,"result":"passed"}` + "       \n"
	write := strings.Replace(frame, statusNonce, statusRecord, 1)
	for _, tc := range []struct {
		name           string
		op             StatusOperation
		request, reply string
	}{
		{"api", StatusChallenge, statusNonce, "api:" + statusNonce},
		{"wrong nonce", StatusChallenge, statusNonce, "status:" + statusRecord},
		{"lost create", StatusCreate, statusRecord, ""},
		{"wrong create", StatusCreate, statusRecord, strings.Replace(write, "passed", "failed", 1)},
		{"wrong result", StatusRead, statusNonce, strings.Replace(frame, "passed", "failed", 1)},
		{"wrong build", StatusRead, statusNonce, strings.Replace(frame, "128", "129", 1)},
		{"wrong revision", StatusRead, statusNonce, strings.Replace(frame, "1a2b", "2a2b", 1)},
		{"other request", StatusRead, statusNonce, write},
		{"bad padding", StatusRead, statusNonce, strings.Replace(frame, "  ", " \t", 1)},
		{"truncated", StatusRead, statusNonce, frame[:len(frame)-1]},
		{"trailing", StatusRead, statusNonce, frame + "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, in, out := statusPair(t, tc.op)
			if _, err := out.WriteString(tc.reply); err != nil {
				t.Fatal(err)
			}
			out.Close()
			if got, err := p.Exchange(t.Context(), tc.request); err == nil || got != nil {
				t.Fatal("accepted wrong reply")
			}
			if sent, err := io.ReadAll(in); err != nil || string(sent) != tc.request {
				t.Fatal("wrong request", err)
			}
			if _, err := p.Exchange(t.Context(), tc.request); err != os.ErrClosed {
				t.Fatal("reused failed probe", err)
			}
		})
	}
}

func TestStatusStaleSeries(t *testing.T) {
	p, in, out := statusPair(t, StatusSeries)
	r, err := buildstatus.ParseRecord(statusRecord)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := buildstatus.Reply(statusNonce, r)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := out.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Exchange(t.Context(), statusNonce); err != nil {
		t.Fatal(err)
	}
	next := strings.Repeat("b", 32)
	if got, err := p.Exchange(t.Context(), next); err == nil || got != nil {
		t.Fatal("accepted stale series reply")
	}
	if _, err := p.Exchange(t.Context(), next); err != os.ErrClosed {
		t.Fatal("reused broken series", err)
	}
	if sent, err := io.ReadAll(in); err != nil || string(sent) != statusNonce+next {
		t.Fatal("wrong series requests", err)
	}
}

func TestStatusFinalEOF(t *testing.T) {
	p, _, out := statusPair(t, StatusChallenge)
	if _, err := out.WriteString("status:" + statusNonce); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Exchange(t.Context(), statusNonce); !errors.Is(err, os.ErrDeadlineExceeded) || got != nil {
		t.Fatal("accepted reply without EOF or missed deadline", err)
	}
}

func TestStatusCancel(t *testing.T) {
	p, in, _ := statusPair(t, StatusSeries)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := p.Exchange(ctx, statusNonce)
		done <- err
	}()
	if _, err := io.ReadFull(in, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exchange(t.Context(), statusNonce); err != os.ErrClosed {
		t.Fatal("concurrent probe", err)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, os.ErrClosed) {
			t.Fatal("missing cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stuck probe")
	}
	if _, err := p.Exchange(t.Context(), statusNonce); err != os.ErrClosed {
		t.Fatal("reused canceled series", err)
	}
}
