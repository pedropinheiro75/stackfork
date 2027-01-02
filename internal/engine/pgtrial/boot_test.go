//go:build linux || darwin

package pgtrial

import (
	"encoding/binary"
	"errors"
	"math"
	"os"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func visitStart(t *testing.T) (*recovery.Store, recovery.Record) {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := recovery.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	stopped, err := store.Create(recovery.Key{Project: [32]byte{7}, Volume: 1})
	if err != nil {
		t.Fatal(err)
	}
	start, err := store.Update(stopped, recovery.Starting)
	if err != nil {
		t.Fatal(err)
	}
	return store, start
}

func visitWake(t *testing.T, store *recovery.Store, start recovery.Record) recovery.Record {
	t.Helper()
	ready, err := store.Update(start, recovery.Ready)
	if err != nil {
		t.Fatal(err)
	}
	asleep, err := store.Update(ready, recovery.Sleeping)
	if err != nil {
		t.Fatal(err)
	}
	next, err := store.Wake(asleep)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func sessionBoot(t *testing.T, generation uint64, prior int64) (VisitBoot, relay.Route) {
	t.Helper()
	store, start := visitStart(t)
	for start.Generation < generation {
		start = visitWake(t, store, start)
	}
	want := VisitBoot{Fresh: generation == 2, Prior: prior, Control: [32]byte{31: 5}}
	data, err := want.Encode(store, start)
	if err != nil {
		t.Fatal(err)
	}
	route := relay.Route{Project: start.Project, Generation: start.Generation, Service: 1}
	got, err := DecodeVisitBoot(data, route)
	if err != nil || got != want {
		t.Fatalf("boot mismatch: %v", err)
	}
	return got, route
}

func TestVisitBootReservation(t *testing.T) {
	store, start := visitStart(t)
	first := VisitBoot{Fresh: true, Control: [32]byte{9}}
	deny := func(s *recovery.Store, r recovery.Record, b VisitBoot) {
		t.Helper()
		if data, err := b.Encode(s, r); err == nil || data != nil {
			t.Fatal("accepted invalid launch")
		}
	}
	deny(nil, start, first)
	for _, phase := range []recovery.Phase{recovery.Ready, recovery.Sleeping, recovery.Stopped} {
		r := start
		r.Phase = phase
		deny(store, r, first)
	}
	r := start
	r.Volume = 2
	deny(store, r, first)
	r = start
	r.Project[1] = 9
	deny(store, r, first)
	deny(store, start, VisitBoot{Fresh: true})
	deny(store, start, VisitBoot{Fresh: true, Prior: 1, Control: first.Control})
	deny(store, start, VisitBoot{Control: first.Control})
	next := visitWake(t, store, start)
	if data, err := first.Encode(store, start); !errors.Is(err, recovery.ErrStale) || data != nil {
		t.Fatal("stale reservation", err)
	}
	deny(store, next, first)
	deny(store, next, VisitBoot{Prior: -1, Control: first.Control})
	next = visitWake(t, store, next)
	resume := VisitBoot{Prior: math.MaxInt64, Control: first.Control}
	raw, err := resume.Encode(store, next)
	if err != nil {
		t.Fatal(err)
	}
	route := relay.Route{Project: next.Project, Generation: 4, Service: 1}
	if got, err := DecodeVisitBoot(raw, route); err != nil || got != resume {
		t.Fatal("lost count at limit", err)
	}
	if got, err := store.Load(start.Key); err != nil || got != next {
		t.Fatal("changed journal", err)
	}
}

func TestVisitBootInput(t *testing.T) {
	store, start := visitStart(t)
	boot := VisitBoot{Fresh: true, Control: [32]byte{31: 1}}
	raw, err := boot.Encode(store, start)
	if err != nil || len(raw) != 82 {
		t.Fatal("unexpected boot encoding", err)
	}
	route := relay.Route{Project: start.Project, Generation: start.Generation, Service: 1}
	refuse := func(b []byte, r relay.Route) {
		t.Helper()
		if got, err := DecodeVisitBoot(b, r); err == nil || got != (VisitBoot{}) {
			t.Fatal("accepted bad boot input")
		}
	}
	for i := range raw {
		refuse(raw[:i], route)
	}
	refuse(append(raw, 0), route)
	other := route
	other.Project[1] = 1
	refuse(raw, other)
	other = route
	other.Service = 2
	refuse(raw, other)
	other = route
	other.Generation++
	refuse(raw, other)
	for _, edit := range []func([]byte){
		func(b []byte) { b[0]++ },
		func(b []byte) { b[1] = 0 },
		func(b []byte) { b[1] = 2 },
		func(b []byte) { b[1] = 3 },
		func(b []byte) { b[49] = 1 },
		func(b []byte) { b[81] = 0 },
	} {
		bad := append([]byte(nil), raw...)
		edit(bad)
		refuse(bad, route)
	}
	binary.BigEndian.PutUint64(raw[34:42], 3)
	refuse(raw, other)
	raw[1] = 2
	raw[42] = 0x80
	refuse(raw, other)
}
