package visithttp

import (
	"errors"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// Session belongs to the supervisor of one HTTP generation. Do not copy it.
type Session struct {
	mu            sync.Mutex
	failed        chan struct{}
	total         int64
	remaining     int
	last          time.Time
	busy, retired bool
}

// Failed closes on an uncertain exchange or a failed response write.
func (s *Session) Failed() <-chan struct{} { return s.failed }

// RetireIfIdle closes admission and returns the confirmed total after a
// quiet interval or when no visits remain. Zero requests a planned stop
// between visits. Only use the total when retired is true and err is nil.
// The owner must still drain the route and confirm guest shutdown.
func (s *Session) RetireIfIdle(quiet time.Duration) (total int64, retired bool, err error) {
	if quiet < 0 {
		return 0, false, errors.New("negative idle interval")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.failed:
		return 0, false, errors.New("visit outcome uncertain")
	default:
	}
	if !s.retired {
		if s.busy || (!s.full() && time.Since(s.last) < quiet) {
			return 0, false, nil
		}
		s.retired = true
	}
	return s.total, true, nil
}

func newSession(prior int64) *Session {
	// Reserve the readiness and shutdown turns on the same series link.
	return &Session{total: prior, remaining: relay.SeriesLimit - 2, last: time.Now(), failed: make(chan struct{})}
}

func (s *Session) full() bool {
	return s.remaining == 0 || s.total == math.MaxInt64
}

// Only the admitted writer may call finish. Keep busy set through the
// response write without holding the lock during guest or socket I/O.
func (s *Session) begin() (int64, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retired || s.full() {
		return 0, http.StatusServiceUnavailable
	}
	if s.busy {
		return 0, http.StatusConflict
	}
	s.busy = true
	return s.total + 1, http.StatusOK
}

func (s *Session) finish(ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.busy = false
	if !ok {
		s.retired = true
		close(s.failed)
		return
	}
	s.total++
	s.remaining--
	s.last = time.Now()
}
