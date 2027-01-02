package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/pgtrial"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

func TestCounterAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		payload     string
		open, valid bool
	}{
		{"\x01", false, true},
		{"", false, false},
		{"\x00", false, false},
		{"\x01\x00", false, false},
		{"\x01", true, false},
		{"", true, false},
	} {
		r, w, err := os.Pipe()
		check(err)
		_, err = w.WriteString(tc.payload)
		check(err)
		if !tc.open {
			check(w.Close())
		}
		got := counterAcknowledged(r)
		check(r.Close())
		if tc.open {
			check(w.Close())
		}
		if (got == nil) != tc.valid {
			t.Fatalf("payload %q open %v: %v", tc.payload, tc.open, got)
		}
	}
}

type visitReaper struct {
	changed chan os.Signal
	calls   int
	err     error
}

func (s *visitReaper) Changed() <-chan os.Signal { return s.changed }
func (s *visitReaper) Reap(context.Context) (bool, error) {
	s.calls++
	return s.calls == 2, s.err
}

func TestCounterRetirement(t *testing.T) {
	s := &visitReaper{changed: make(chan os.Signal, 1)}
	s.changed <- syscall.SIGCHLD
	if err := waitCounterJobs(t.Context(), s); err != nil || s.calls != 2 {
		t.Fatal("did not drain children", err)
	}
	s.err = syscall.EIO
	if err := waitCounterJobs(t.Context(), s); !errors.Is(err, syscall.EIO) {
		t.Fatal("lost reap error", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := waitCounterJobs(ctx, &visitReaper{}); !errors.Is(err, context.Canceled) {
		t.Fatal("lost cancellation", err)
	}
	if _, err := counterExit(&guest.Child{}); err == nil {
		t.Fatal("accepted missing retirement and usage")
	}
}

func TestCounterAbort(t *testing.T) {
	var jobs counterJobs
	check(jobs.Abort(t.Context()))
	if err := jobs.StartDatabase(t.Context(), pgtrial.VisitBoot{Control: [32]byte{1}}, [2]*os.File{}); !errors.Is(err, recovery.ErrInvalid) {
		t.Fatal("accepted wrong control", err)
	}
	if _, _, _, err := jobs.Finish(t.Context()); err == nil {
		t.Fatal("finished without launching")
	}
	r, w, err := os.Pipe()
	check(err)
	jobs.stop = r
	check(jobs.Abort(t.Context()))
	check(jobs.Abort(t.Context()))
	if _, err := r.Stat(); !errors.Is(err, os.ErrClosed) {
		t.Fatal("stop reader remains open", err)
	}
	check(w.Close())
}

func TestCounterControl(t *testing.T) {
	dir := t.TempDir()
	check(os.Chmod(dir, 0700))
	store, err := recovery.OpenCommitted(dir)
	check(err)
	defer store.Close()
	h := guest.PostgresHandoff{
		Store: store, Control: [32]byte{1},
		A: postgresKey([32]byte{1}, guest.VolumeA),
		B: postgresKey([32]byte{1}, guest.VolumeB),
	}
	_, err = store.Create(h.A)
	check(err)
	b, err := store.Create(h.B)
	check(err)

	root := t.TempDir()
	check(os.Chmod(root, 0700))
	v, err := os.OpenRoot(root)
	check(err)
	defer v.Close()
	lease, err := lockPostgresVolume(v)
	check(err)
	defer lease.Close()
	check(v.MkdirAll("cluster/global", 0700))
	check(v.WriteFile("cluster/PG_VERSION", []byte("17\n"), 0600))
	data := make([]byte, 8192)
	check(v.WriteFile("cluster/global/pg_control", data, 0600))
	got, err := readCounterControl(v, h)
	if err != nil || got != sha256.Sum256(data) {
		t.Fatal("new digest", err)
	}
	reject := func(bad guest.PostgresHandoff) {
		t.Helper()
		if _, err := readCounterControl(v, bad); !errors.Is(err, recovery.ErrInvalid) {
			t.Fatal("accepted invalid handoff", err)
		}
	}
	bad := h
	bad.Control = got
	reject(bad)
	bad = h
	bad.A.Project[0] ^= 1
	reject(bad)
	bad = h
	bad.B.Project[0] ^= 1
	reject(bad)
	_, err = store.Update(b, recovery.Starting)
	check(err)
	reject(h)
}
