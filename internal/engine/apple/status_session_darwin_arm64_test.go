//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

var (
	statusPhases = []string{"status:create", "status:resume", "status:restore"}
	statusOwner  = [32]byte{1, 31: 9}

	// The literal encodings keep the wire format independent of Encode.
	statusClaims = []struct {
		name, encoded string
		record        buildstatus.Record
	}{
		{"passed", statusRecord, buildstatus.Record{Revision: "1a2b3c4d5e6f", Build: 128, Result: "passed"}},
		{"failed", "01020f1e2d3c4b5a0001117100000000", buildstatus.Record{Revision: "0f1e2d3c4b5a", Build: 70001, Result: "failed"}},
	}
)

func openStatusSession(t *testing.T, phase string, record buildstatus.Record) statusSession {
	t.Helper()
	s, err := newStatusSession(phase, statusOwner, record)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// statusSlots lists the relay slots that guest init serves in each phase.
func statusSlots(phase string) []byte {
	switch phase {
	case "status:create":
		return []byte{1, 2}
	case "status:restore":
		return bytes.Repeat([]byte{2}, relay.SeriesLimit)
	}
	return []byte{2}
}

type statusServed struct {
	requests []string
	err      error
}

// serveStatusRecord answers each slot with the given record and reports
// the requests that reached the guest.
func serveStatusRecord(ctx context.Context, job *relay.Link, record buildstatus.Record, slots []byte) <-chan statusServed {
	done := make(chan statusServed, 1)
	go func() {
		var got statusServed
		for _, slot := range slots {
			got.err = job.Respond(ctx, slot, func(_ context.Context, p []byte) ([]byte, error) {
				got.requests = append(got.requests, string(p))
				return buildstatus.Reply(string(p), record)
			})
			if got.err != nil {
				break
			}
		}
		done <- got
	}()
	return done
}

// checkUnusedSlot fails if an earlier exchange consumed the slot.
func checkUnusedSlot(t *testing.T, ctx context.Context, host, job *relay.Link, slot byte) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- job.Respond(ctx, slot, func(_ context.Context, p []byte) ([]byte, error) { return p, nil })
	}()
	if reply, err := host.Call(ctx, slot, []byte("unused")); err != nil || string(reply) != "unused" {
		t.Fatal("slot already used", slot, err)
	}
	if err := <-done; err != nil {
		t.Fatal("slot already served", slot, err)
	}
}

func TestStatusSessionEncoding(t *testing.T) {
	key := relay.Key{7, 31: 8}
	seen := map[[32]byte]bool{}
	for _, claim := range statusClaims {
		// Guest init derives the marker from these same three values.
		identity := sha256.Sum256([]byte(string(statusOwner[:]) + claim.encoded + guest.StatusPin))
		for _, phase := range statusPhases {
			s := openStatusSession(t, phase, claim.record)
			data, err := s.payload(key)
			if err != nil || string(data) != string(key[:])+string(statusOwner[:])+claim.encoded+phase {
				t.Fatal("wrong status payload", claim.name, phase, err)
			}
			if s.identity() != identity {
				t.Fatal("wrong status identity", claim.name, phase)
			}
		}
		for _, change := range []func(*statusSession){
			func(*statusSession) {},
			func(s *statusSession) { s.owner[31]++ },
			func(s *statusSession) { s.record.Build++ },
			func(s *statusSession) { s.record.Revision = "2" + s.record.Revision[1:] },
			func(s *statusSession) {
				if s.record.Result == "passed" {
					s.record.Result = "failed"
				} else {
					s.record.Result = "passed"
				}
			},
		} {
			s := openStatusSession(t, "status:resume", claim.record)
			change(&s)
			id := s.identity()
			if id == ([32]byte{}) || seen[id] {
				t.Fatal("substitution kept the status identity", claim.name)
			}
			seen[id] = true
		}
	}
	if data, err := openStatusSession(t, "status:create", statusClaims[0].record).payload(relay.Key{}); err == nil || data != nil {
		t.Fatal("accepted zero relay key")
	}
}

func TestStatusSessionInputs(t *testing.T) {
	good := openStatusSession(t, "status:create", statusClaims[1].record)
	host, job := statusLinks(t, good, good)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name   string
		change func(*statusSession)
	}{
		{"zero", func(s *statusSession) { *s = statusSession{} }},
		{"no phase", func(s *statusSession) { s.phase = "" }},
		{"bare phase", func(s *statusSession) { s.phase = "status" }},
		{"other phase", func(s *statusSession) { s.phase = "status:other" }},
		{"padded phase", func(s *statusSession) { s.phase += " " }},
		{"api phase", func(s *statusSession) { s.phase = "api:create" }},
		{"owner", func(s *statusSession) { s.owner = [32]byte{} }},
		{"record", func(s *statusSession) { s.record = buildstatus.Record{} }},
		{"build", func(s *statusSession) { s.record.Build = 0 }},
		{"result", func(s *statusSession) { s.record.Result = "unknown" }},
		{"no result", func(s *statusSession) { s.record.Result = "" }},
		{"short revision", func(s *statusSession) { s.record.Revision = s.record.Revision[1:] }},
		{"upper revision", func(s *statusSession) { s.record.Revision = "0F1E2D3C4B5A" }},
		{"zero revision", func(s *statusSession) { s.record.Revision = "000000000000" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := good
			tc.change(&bad)
			if s, err := newStatusSession(bad.phase, bad.owner, bad.record); err == nil || s != (statusSession{}) {
				t.Fatal("constructed invalid status session")
			}
			// Bypass the constructor. Each use must refuse on its own.
			if data, err := bad.payload(relay.Key{1}); err == nil || data != nil {
				t.Fatal("encoded invalid status session")
			}
			if bad.identity() != ([32]byte{}) {
				t.Fatal("identified invalid status session")
			}
			if err := bad.exchange(ctx, host); err == nil || errors.Is(err, relay.ErrProtocol) || ctx.Err() != nil {
				t.Fatal("invalid session reached the relay", err)
			}
		})
	}
	if good.exchange(ctx, nil) == nil {
		t.Fatal("accepted missing link")
	}
	// None of the refusals sent a request or consumed a slot.
	done := serveStatusRecord(ctx, job, good.record, statusSlots(good.phase))
	if err := good.exchange(ctx, host); err != nil {
		t.Fatal(err)
	}
	if got := <-done; got.err != nil || len(got.requests) != 2 || got.requests[0] != statusClaims[1].encoded {
		t.Fatal("wrong requests after refusals", got.err)
	}
}

func TestStatusSessionExchange(t *testing.T) {
	for _, claim := range statusClaims {
		for _, phase := range statusPhases {
			t.Run(claim.name+"/"+phase, func(t *testing.T) {
				s := openStatusSession(t, phase, claim.record)
				host, job := statusLinks(t, s, s)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				slots := statusSlots(phase)
				done := serveStatusRecord(ctx, job, claim.record, slots)
				if err := s.exchange(ctx, host); err != nil {
					t.Fatal(err)
				}
				got := <-done
				if got.err != nil || len(got.requests) != len(slots) {
					t.Fatal("wrong request count", len(got.requests), got.err)
				}
				reads := got.requests
				if phase == "status:create" {
					if reads[0] != claim.encoded {
						t.Fatal("wrong create request")
					}
					reads = reads[1:]
				} else {
					// Only creation may touch the write slot.
					checkUnusedSlot(t, ctx, host, job, 1)
				}
				seen := map[string]bool{claim.encoded: true}
				for _, token := range reads {
					if len(token) != buildstatus.RecordSize || seen[token] {
						t.Fatal("reused status challenge")
					}
					seen[token] = true
				}
				// The link has no further write or read budget.
				if err := s.exchange(ctx, host); !errors.Is(err, relay.ErrProtocol) {
					t.Fatal("repeated status exchange", err)
				}
			})
		}
	}
}

// Both ends share the route here. Only the host's record check can catch
// a guest that returns another claim in a valid frame.
func TestStatusSessionWrongRecord(t *testing.T) {
	want := statusClaims[1].record
	for _, tc := range []struct {
		name   string
		change func(*buildstatus.Record)
	}{
		{"result", func(r *buildstatus.Record) { r.Result = "passed" }},
		{"build", func(r *buildstatus.Record) { r.Build-- }},
		{"revision", func(r *buildstatus.Record) { r.Revision = "0f1e2d3c4b5b" }},
		{"other", func(r *buildstatus.Record) { *r = statusClaims[0].record }},
	} {
		for _, phase := range statusPhases {
			t.Run(tc.name+"/"+phase, func(t *testing.T) {
				s := openStatusSession(t, phase, want)
				host, job := statusLinks(t, s, s)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				other := want
				tc.change(&other)
				// The first wrong reply must end the exchange.
				done := serveStatusRecord(ctx, job, other, statusSlots(phase)[:1])
				if err := s.exchange(ctx, host); !errors.Is(err, errStatusReply) {
					t.Fatal("accepted another build record", err)
				}
				if got := <-done; got.err != nil || len(got.requests) != 1 {
					t.Fatal("wrong request count", len(got.requests), got.err)
				}
				if phase == "status:create" {
					checkUnusedSlot(t, ctx, host, job, 2)
				}
			})
		}
	}
}

func TestStatusSessionLostReply(t *testing.T) {
	s := openStatusSession(t, "status:create", statusClaims[1].record)
	host, job := statusLinks(t, s, s)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lost := errors.New("lost reply")
	served := make(chan error, 1)
	go func() {
		served <- job.Respond(ctx, 1, func(_ context.Context, p []byte) ([]byte, error) {
			if string(p) != statusClaims[1].encoded {
				return nil, errors.New("wrong create input")
			}
			// The guest has the record. Drop the connection before the reply.
			job.Close()
			return nil, lost
		})
	}()
	if err := s.exchange(ctx, host); err == nil || errors.Is(err, errStatusReply) || ctx.Err() != nil {
		t.Fatal("expected a lost create reply", err)
	}
	if err := <-served; !errors.Is(err, lost) {
		t.Fatal("create request did not arrive", err)
	}
	if err := s.exchange(ctx, host); !errors.Is(err, relay.ErrProtocol) {
		t.Fatal("retried the write", err)
	}
}

func TestStatusSessionCancelSeries(t *testing.T) {
	s := openStatusSession(t, "status:restore", statusClaims[1].record)
	host, job := statusLinks(t, s, s)
	budget, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	ctx, cancel := context.WithCancel(budget)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- s.exchange(ctx, host) }()
	for i := range 3 {
		err := job.Respond(budget, 2, func(handler context.Context, p []byte) ([]byte, error) {
			if i == 2 {
				cancel()
				<-handler.Done()
				return nil, handler.Err()
			}
			return buildstatus.Reply(string(p), s.record)
		})
		if (i < 2 && err != nil) || (i == 2 && !errors.Is(err, context.Canceled)) {
			t.Fatal("wrong series turn", i, err)
		}
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatal("series cancellation lost", err)
	}
	if err := s.exchange(budget, host); !errors.Is(err, relay.ErrProtocol) {
		t.Fatal("resumed a cancelled series", err)
	}
}
