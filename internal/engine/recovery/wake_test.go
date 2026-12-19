//go:build linux || darwin

package recovery

import (
	"errors"
	"os"
	"testing"
)

func TestWakeAfterReopen(t *testing.T) {
	dir := privateDir(t)
	s := openStore(t, dir)
	other := Key{Project: [32]byte{2}, Volume: 2}
	stopped, err := s.Create(other)
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.Create(key)
	if err != nil {
		t.Fatal(err)
	}
	update := func(r Record, phase Phase) Record {
		t.Helper()
		got, err := s.Update(r, phase)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	sleep := update(update(r, Starting), Sleeping)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openStore(t, dir)
	for _, prev := range []Record{sleep, stopped} {
		if got, err := s.Recover(prev.Key); err != nil || got != prev {
			t.Fatal("unexpected restart", got, err)
		}
	}
	refuse := func(prev Record, want error) {
		t.Helper()
		if got, err := s.Wake(prev); !errors.Is(err, want) || got != (Record{}) {
			t.Fatalf("wake returned %+v, %v, want no launch and %v", got, err, want)
		}
	}
	refuse(stopped, ErrNotSleeping)
	refuse(Record{}, ErrInvalid)
	foreign := sleep
	foreign.Project = other.Project
	refuse(foreign, ErrInvalid)

	// A stop can supersede sleep without changing the generation.
	manual := update(sleep, Stopped)
	refuse(sleep, ErrStale)
	refuse(manual, ErrNotSleeping)
	sleep = update(update(manual, Starting), Sleeping)
	refuse(manual, ErrStale)
	candidates := make(chan error, 12)
	for range cap(candidates) {
		go func(prev Record) {
			got, err := s.Wake(prev)
			if err == nil && (got.Phase != Starting || got.Generation != prev.Generation+1 || got.Key != key) {
				t.Error("wrong reservation", got)
			}
			candidates <- err
		}(sleep)
	}
	winners := 0
	for range cap(candidates) {
		switch err := <-candidates; err {
		case nil:
			winners++
		case ErrStale:
		default:
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatal("launch count", winners)
	}
	start, err := s.Load(key)
	if err != nil {
		t.Fatal(err)
	}
	refuse(start, ErrNotSleeping)
	if _, err := s.Update(sleep, Stopped); err != ErrStale {
		t.Fatal("stop accepted an old generation", err)
	}
	update(start, Stopped)
	if _, err := s.Update(start, Ready); err != ErrStale {
		t.Fatal("late ready after stop", err)
	}
	current, err := s.Load(key)
	if err != nil {
		t.Fatal(err)
	}
	ready := update(update(current, Starting), Ready)
	refuse(ready, ErrNotSleeping)
	later := update(ready, Sleeping)
	refuse(sleep, ErrStale)
	reserved, err := s.Wake(later)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	refuse(later, os.ErrClosed)
	refuse(stopped, os.ErrClosed)

	// A crash after the durable reservation requires a new generation.
	s = openStore(t, dir)
	if got, err := s.Recover(key); err != nil || got.Phase != Starting || got.Generation != reserved.Generation+1 {
		t.Fatal("failed to recover interrupted wake", got, err)
	}
	if got, err := s.Load(other); err != nil || got != stopped {
		t.Fatal("other project changed", got, err)
	}
}

func TestWakeExhausted(t *testing.T) {
	s := openStore(t, privateDir(t))
	r := Record{key, ^uint64(0), Sleeping}
	if err := os.WriteFile(s.path(key), encode(r), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Wake(r); err != ErrInvalid {
		t.Fatal("generation wrapped", err)
	}
	if got, err := s.Load(key); err != nil || got != r {
		t.Fatal("changed exhausted record", got, err)
	}
}
