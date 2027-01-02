package main

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/pgtrial"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func TestCounterBootInput(t *testing.T) {
	for _, name := range []string{"valid", "short", "extra", "project", "generation", "control", "key", "reuse", "public", "digest", "job-key", "hello-key", "alias"} {
		t.Run(name, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			check(err)
			defer root.Close()
			raw := make([]byte, 104)
			raw[0], raw[40], raw[72] = 1, 2, 3
			binary.BigEndian.PutUint64(raw[32:], 257)
			switch name {
			case "short":
				raw = raw[:103]
			case "extra":
				raw = append(raw, 0)
			case "project":
				raw[0] = 0
			case "generation":
				binary.BigEndian.PutUint64(raw[32:], 1)
			case "control":
				raw[40] = 0
			case "key":
				raw[72] = 0
			case "reuse":
				raw[72] = 4
			case "public":
				raw[72] = 1
			case "digest":
				raw[72] = 2
			case "job-key", "hello-key":
				check(root.WriteFile(name, nil, 0600))
			}
			check(root.WriteFile("counter-trial", raw, 0600))
			if name == "alias" {
				check(root.Link("counter-trial", "copy"))
			}
			got, err := readCounterBoot(root, control.Key{4})
			if name != "valid" {
				if !errors.Is(err, recovery.ErrInvalid) || got != (counterBoot{}) {
					t.Fatal("expected boot refusal", err)
				}
				return
			}
			want := counterBoot{project: [32]byte{1}, generation: 257, control: [32]byte{2}, key: relay.Key{3}}
			if got != want || err != nil {
				t.Fatal("wrong boot input", err)
			}
			if _, err := root.Lstat("counter-trial"); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("boot key retained", err)
			}
		})
	}
}

type counterStart struct {
	counterJobs
	got  pgtrial.VisitBoot
	fail error
}

func (s *counterStart) StartDatabase(_ context.Context, boot pgtrial.VisitBoot, _ [2]*os.File) error {
	s.got = boot
	return s.fail
}

func TestCounterBootRelay(t *testing.T) {
	dir := t.TempDir()
	check(os.Chmod(dir, 0700))
	store, err := recovery.Open(dir)
	check(err)
	defer store.Close()
	stopped, err := store.Create(recovery.Key{Project: [32]byte{1}, Volume: 1})
	check(err)
	start, err := store.Update(stopped, recovery.Starting)
	check(err)
	want := pgtrial.VisitBoot{Fresh: true, Control: [32]byte{2}}
	record, err := want.Encode(store, start)
	check(err)
	for _, name := range []string{"admitted", "other disk", "other generation", "stale control", "other key"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			key := relay.NewKey()
			boot := counterBoot{project: start.Project, generation: start.Generation, control: want.Control, key: key}
			switch name {
			case "other disk":
				boot.project[0]++
			case "other generation":
				boot.generation++
			case "stale control":
				boot.control[0]++
			case "other key":
				boot.key = relay.NewKey()
			}
			a, b := net.Pipe()
			host, err := relay.OpenSeries(a, relay.Host, relay.Route{Project: start.Project, Generation: start.Generation, Service: 1}, key)
			check(err)
			defer host.Close()
			deadline, _ := ctx.Deadline()
			check(host.SetDeadline(deadline))
			jobs := &counterStart{fail: errors.New("stop before fork")}
			done := make(chan error, 1)
			go func() { done <- boot.serve(ctx, b, jobs) }()
			_, sendErr := host.Write(record)
			err = <-done
			if err == nil || ctx.Err() != nil || boot.key != (relay.Key{}) {
				t.Fatal("expected prompt closure and key removal", err)
			}
			if name == "admitted" {
				if sendErr != nil || jobs.got != want || !errors.Is(err, jobs.fail) {
					t.Fatal("valid reservation did not reach database start", sendErr, err)
				}
			} else if jobs.got != (pgtrial.VisitBoot{}) {
				t.Fatal("started database on invalid reservation")
			}
		})
	}
}

func TestCounterSpare(t *testing.T) {
	path := t.TempDir()
	check(counterSpare(path))
	root, err := os.OpenRoot(path)
	check(err)
	defer root.Close()
	lease, err := lockPostgresVolume(root)
	check(err)
	if err := counterSpare(path); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal("expected lease conflict", err)
	}
	check(lease.Close())
	check(root.WriteFile("unexpected", nil, 0600))
	if err := counterSpare(path); !errors.Is(err, recovery.ErrInvalid) {
		t.Fatal("accepted nonempty volume", err)
	}
}
