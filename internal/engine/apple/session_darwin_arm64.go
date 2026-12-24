//go:build enginevm

package apple

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

const (
	readPreference         = "stackfork-reads-v1"
	readTimeout            = 3 * time.Second
	continuationPreference = "stackfork-reads-v2"
	finishPreference       = "stackfork-finish-v2"
)

// The first turn can opt in. Each later cold turn must explicitly
// renew or finish. A missing header never ends a running sequence.
func continuationChoice(req *http.Request, turn string) string {
	prefer := req.Header.Values("Prefer")
	label := req.Header.Values("Stackfork-Read")
	if len(prefer) == 1 && len(label) == 1 && label[0] == turn {
		switch prefer[0] {
		case continuationPreference:
			return continuationPreference
		case finishPreference:
			if turn != "first" {
				return finishPreference
			}
		}
	}
	return ""
}

func (r *probeReads) terminal() bool {
	// A resumed continuation has just the verifier and one fresh URL.
	return r.warm && (r.previousHash != "" || r.generation > 3 && !r.renew.Load())
}

// Only the winner of the first shared GET can negotiate a v1 session.
// Older clients can still omit the turn and read twice on this boot.
func preferSession(req *http.Request) bool {
	prefer := req.Header.Values("Prefer")
	turn := req.Header.Values("Stackfork-Read")
	return len(prefer) == 1 && prefer[0] == readPreference && len(turn) == 1 && turn[0] == "first"
}

// A delayed request competes for this offer only, even if another
// request has already completed and the owner has published a new one.
type readOffer struct {
	label string
	until time.Time
	used  atomic.Bool
}

func (a *readOffer) admit(req *http.Request) (int, int, string) {
	if req.Method == http.MethodHead {
		if !a.used.Load() && time.Now().Before(a.until) {
			return -1, http.StatusNoContent, a.label
		}
		return -1, http.StatusNoContent, "busy"
	}
	want := req.Header.Values("Stackfork-Read")
	if len(want) != 1 || want[0] != a.label {
		return -1, http.StatusConflict, ""
	}
	if time.Now().Before(a.until) && a.used.CompareAndSwap(false, true) {
		return 1, http.StatusOK, a.label
	}
	return -1, http.StatusServiceUnavailable, "busy"
}

// The first reply already used one relay turn. Keep enough of the
// owner's remaining budget for a full dispatch, quiet and scheduling.
// Expiry closes admission, never a reply that has already won its turn.
func (r *probeReads) sessionReads(ctx context.Context, done <-chan struct{}, out io.Writer) error {
	end, _ := ctx.Deadline()
	cutoff := end.Add(-readTimeout - trialQuiet - 250*time.Millisecond)
	quiet := time.Now().Add(trialQuiet)
	for n := 1; n < relay.SeriesLimit && time.Now().Before(cutoff); n++ {
		a := &readOffer{label: "warm", until: quiet}
		if n > 1 {
			a.label = fmt.Sprintf("warm-%d", n)
		}
		if r.renew.Load() {
			a.label = fmt.Sprintf("warm-%d-%d", r.generation, n)
		}
		if cutoff.Before(quiet) {
			a.until = cutoff
		}
		r.offer.Store(a)
		if n == 1 {
			if _, err := fmt.Fprintln(out, "warm"); err != nil {
				return err
			}
		}
		expired, err := r.waitForRead(ctx, done, &a.used, time.After(time.Until(a.until)))
		if err != nil {
			return err
		}
		if expired {
			break
		}
		quiet = time.Now().Add(trialQuiet)
	}
	return waitQuiet(ctx, done, quiet)
}

func waitQuiet(ctx context.Context, done <-chan struct{}, until time.Time) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return context.Canceled
	case <-time.After(time.Until(until)):
		return nil
	}
}
