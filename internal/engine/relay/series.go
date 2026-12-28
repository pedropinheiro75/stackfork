package relay

import "sync/atomic"

// SeriesLimit bounds the number of serial calls in slot 2 of a series link.
const SeriesLimit = 32
const seriesFrame byte = 0x52
const firstSeriesFrame byte = 0x51

func (l *Link) serial(id byte) *series {
	if id == 2 {
		return l.series
	}
	if id == 1 && l.series != nil {
		return l.series.first
	}
	return nil
}

func seriesID(id byte) byte { return 0x50 | id }

// OpenSeries reserves slot 2 for successive request/reply pairs on one
// route. Each payload has at most Limit-1 bytes. A failed turn retires
// that slot. Slot 1 and the control stream still have their usual lifetime.
func OpenSeries(wire Wire, role Role, route Route, key Key) (*Link, error) {
	return openLink(wire, role, route, Route{}, key, newSeries(role))
}

func newSeries(role Role) *series {
	s := &series{limit: SeriesLimit}
	if role == Guest {
		s.expect.Store(1)
	}
	return s
}

type series struct {
	first     *series // The shared wake and the fixed profile also give slot 1 a series.
	fixed     bool    // With first, neither slot ever gets a successor.
	primary   Route   // The original primary route on that profile.
	retry     bool    // Turn 3 is the only turn for the first successor.
	limit     byte
	busy      atomic.Bool
	completed byte          // protected by busy
	expect    atomic.Uint32 // zero until the next inbound frame is permitted
}

func (s *series) turn(route Route, run func(byte) error) error {
	if !s.busy.CompareAndSwap(false, true) {
		return ErrProtocol
	}
	defer s.busy.Store(false)
	if s.completed >= s.limit {
		return ErrProtocol
	}
	next := s.completed + 1
	if s.primary != (Route{}) {
		// The sealed ordinal selects the generation. Never reset it on wake.
		want := s.primary
		if next > 2 {
			want.Generation++
		}
		if s.retry && next > 3 {
			want.Generation++
		}
		if route != want {
			return ErrProtocol
		}
	}
	// Never reuse an ordinal after a timeout or uncertain write.
	s.completed = SeriesLimit
	if err := run(next); err != nil {
		return err
	}
	s.completed = next
	return nil
}

// Grant one receive credit while holding the writer, just before the peer
// can see the request (host) or the previous reply (guest).
func (s *series) grant(sender Role, ordinal byte) {
	if sender == Guest {
		ordinal++
	}
	if ordinal <= s.limit {
		s.expect.Store(uint32(ordinal))
	}
}

func (s *series) deliver(in chan []byte, p []byte) bool {
	if len(p) < 2 || p[0] == 0 || !s.expect.CompareAndSwap(uint32(p[0]), 0) {
		return false
	}
	select {
	case in <- p[1:]:
		return true
	default:
		return false
	}
}

func seriesPayload(n byte, p []byte) ([]byte, error) {
	if len(p) == 0 || len(p) >= Limit {
		return nil, ErrProtocol
	}
	return append([]byte{n}, p...), nil
}
