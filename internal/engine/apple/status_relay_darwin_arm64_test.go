//go:build enginevm

package apple

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// The encoded form of the synthetic build used in the relay tests.
const statusRecord = "01011a2b3c4d5e6f0000008000000000"

func statusLinks(t *testing.T, host, job statusSession) (*relay.Link, *relay.Link) {
	t.Helper()
	key := relay.NewKey()
	a, b := net.Pipe()
	open := func(s statusSession, wire net.Conn, role relay.Role) *relay.Link {
		link, err := probe.OpenStatus(s.phase, s.identity(), wire, role, key)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { link.Close() })
		return link
	}
	return open(host, a, relay.Host), open(job, b, relay.Guest)
}

func TestStatusRelay(t *testing.T) {
	var missing *statusBoot
	for _, phase := range []string{"status", "status:create", "status:resume", "status:restore", "status:other"} {
		if missing.admits(t.Context(), "", phase) {
			t.Fatal("accepted status without boot identity", phase)
		}
	}
	if !missing.admits(t.Context(), "", "api:create") {
		t.Fatal("blocked unrelated boot")
	}

	want := buildstatus.Record{Revision: "1a2b3c4d5e6f", Build: 128, Result: "passed"}
	boot, err := newStatusSession("status:resume", [32]byte{1}, want)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"valid", "stale", "different", "truncated", "padded", "series"} {
		t.Run(name, func(t *testing.T) {
			s := boot
			count := 1
			if name == "series" {
				s.phase = "status:restore"
				count = buildstatus.SeriesLimit
			}
			host, job := statusLinks(t, s, s)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() { result <- s.exchange(ctx, host) }()
			seen := map[string]bool{}
			for range count {
				err := job.Respond(ctx, 2, func(_ context.Context, p []byte) ([]byte, error) {
					token := string(p)
					if seen[token] || token == statusRecord {
						return nil, errors.New("repeated status challenge")
					}
					seen[token] = true
					record := want
					switch name {
					case "stale":
						token = statusRecord
					case "different":
						record.Build++
					}
					body, err := buildstatus.Reply(token, record)
					if err != nil {
						return nil, err
					}
					switch name {
					case "truncated":
						body = body[:len(body)-1]
					case "padded":
						body = append(body, ' ')
					}
					return body, nil
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			err := <-result
			if (err == nil) != (name == "valid" || name == "series") || ctx.Err() != nil {
				t.Fatal("wrong host decision", err)
			}
		})
	}
	for _, name := range []string{"owner", "generation", "record"} {
		t.Run(name, func(t *testing.T) {
			other := boot
			switch name {
			case "owner":
				other.owner[0]++
			case "generation":
				other.phase = "status:create"
			case "record":
				other.record.Result = "failed"
			}
			host, job := statusLinks(t, boot, other)
			if boot.exchange(t.Context(), host) == nil {
				t.Fatal("accepted other route")
			}
			select {
			case <-job.Done():
			case <-time.After(time.Second):
				t.Fatal("accepted mismatched identity")
			}
			if _, err := job.Read(make([]byte, 1)); !errors.Is(err, relay.ErrProtocol) {
				t.Fatal("expected route refusal", err)
			}
		})
	}
	t.Run("cancel_create", func(t *testing.T) {
		s := boot
		s.phase = "status:create"
		host, job := statusLinks(t, s, s)
		budget, stop := context.WithTimeout(t.Context(), 5*time.Second)
		defer stop()
		ctx, cancel := context.WithCancel(budget)
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- s.exchange(ctx, host) }()
		err := job.Respond(budget, 1, func(handler context.Context, p []byte) ([]byte, error) {
			if string(p) != statusRecord {
				return nil, errors.New("wrong create input")
			}
			// The request arrived. Lose the reply after admission.
			cancel()
			<-handler.Done()
			return nil, handler.Err()
		})
		if !errors.Is(err, context.Canceled) || !errors.Is(<-result, context.Canceled) {
			t.Fatal("create cancellation lost", err)
		}
		if err := s.exchange(t.Context(), host); !errors.Is(err, relay.ErrProtocol) {
			t.Fatal("retried the write after cancellation", err)
		}
		if _, err := host.Call(t.Context(), 1, []byte(statusRecord)); !errors.Is(err, relay.ErrProtocol) {
			t.Fatal("write slot available after cancellation", err)
		}
	})
}
