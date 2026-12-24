//go:build enginevm && enginecli

package apple

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// Cancel at the first context check after exclusive creation.
type cancelOnProof struct {
	context.Context
	cancel context.CancelFunc
	path   string
}

func (c cancelOnProof) Err() error {
	if _, err := os.Lstat(c.path); err == nil {
		c.cancel()
	}
	return c.Context.Err()
}

func checkCheckpoint(t *testing.T) {
	sleep := finalSleep()
	sleep.Generation = 4
	if !checkpointSleep(sleep) {
		t.Fatal("refused the second session")
	}
	for _, r := range []recovery.Record{
		finalSleep(),
		{Key: sleep.Key, Generation: 4, Phase: recovery.Stopped},
		{Key: sleep.Key, Generation: 4, Phase: recovery.Ready},
		{Key: sleep.Key, Generation: ^uint64(0), Phase: recovery.Sleeping},
		{Key: recovery.Key{Project: sleep.Project, Volume: 2}, Generation: 4, Phase: recovery.Sleeping},
	} {
		if checkpointSleep(r) {
			t.Fatalf("accepted ineligible checkpoint %+v", r)
		}
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := recovery.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	prior, err := store.Create(sleep.Key)
	if err != nil {
		t.Fatal(err)
	}
	for prior.Generation < sleep.Generation {
		prior, err = store.Update(prior, recovery.Starting)
		if err != nil {
			t.Fatal(err)
		}
		prior, err = store.Update(prior, recovery.Sleeping)
		if err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(dir, "volume.img")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 32<<20); err != nil {
		t.Fatal(err)
	}
	file, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	disk := &cycleDisk{file: file, path: path, expected: recovery.Disk{Size: file.Size(), SHA256: [32]byte{1}}}
	c := &trialCheckpoint{generation: 5, manifest: digest([]byte("prepared"))}
	o := probeOwner{disk: disk, store: store, checkpoint: c}
	const value = "0123456789abcdef0123456789abcdef"
	future := sleep
	future.Generation++
	if err := o.saveCheckpoint(t.Context(), future, value); !errors.Is(err, recovery.ErrStale) {
		t.Fatal("accepted a future journal", err)
	}
	if err := o.saveCheckpoint(t.Context(), sleep, value); !errors.Is(err, recovery.ErrInvalid) {
		t.Fatal("ignored local session count", err)
	}
	c.generation = sleep.Generation
	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if err := o.saveCheckpoint(stopped, sleep, value); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancellation", err)
	}
	proof := filepath.Join(dir, "checkpoint-proof")
	if _, err := os.Lstat(proof); !os.IsNotExist(err) || c.code != "" {
		t.Fatal("published refused checkpoint")
	}
	ctx, cancelDuringSave := context.WithCancel(t.Context())
	defer cancelDuringSave()
	during := cancelOnProof{ctx, cancelDuringSave, proof}
	if err := o.saveCheckpoint(during, sleep, value); !errors.Is(err, context.Canceled) {
		t.Fatal("missed cancellation during checkpoint", err)
	}
	if _, err := os.Lstat(proof); !os.IsNotExist(err) || c.code != "" {
		t.Fatal("proof survived a cancelled save", err)
	}
	if err := o.saveCheckpoint(t.Context(), sleep, value); err != nil {
		t.Fatal(err)
	}
	hash := digest([]byte(value))
	if b, err := os.ReadFile(proof); err != nil || string(b) != hash {
		t.Fatal("wrong checkpoint verifier")
	}
	if err := o.saveCheckpoint(t.Context(), sleep, value); !os.IsExist(err) {
		t.Fatal("overwrote proof", err)
	}
	for _, n := range []uint64{3, 4, 5} {
		code, err := boundReceipt(dir, c.manifest, disk, hash, n)
		if err != nil || (code == c.code) != (n == 4) {
			t.Fatal("receipt generation mismatch", n, err)
		}
	}
	reads := probeReads{warm: true, previousHash: hash}
	if !reads.terminal() {
		t.Fatal("resumed read can renew")
	}

	requireIntact := func() {
		t.Helper()
		if got, err := store.Load(sleep.Key); err != nil || got != sleep {
			t.Fatal("changed sleeping record", got, err)
		}
		if b, err := os.ReadFile(proof); err != nil || string(b) != hash {
			t.Fatal("lost proof before commit", err)
		}
	}
	if err := stopCheckpoint(stopped, store, sleep, proof); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored cancelled stop", err)
	}
	requireIntact()
	if err := stopCheckpoint(t.Context(), store, future, proof); !errors.Is(err, recovery.ErrStale) {
		t.Fatal("accepted stale stop", err)
	}
	requireIntact()
	pending := filepath.Join(dir, "pending")
	if err := os.Mkdir(pending, 0700); err != nil {
		t.Fatal(err)
	}
	if err := stopCheckpoint(t.Context(), store, sleep, proof); !errors.Is(err, os.ErrExist) {
		t.Fatal("lost save error", err)
	}
	requireIntact()
	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}
	// Simulate losing the proof path after validation. The durable
	// stop must still win even if the verifier reappears.
	if err := stopCheckpoint(t.Context(), store, sleep, proof+".missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("lost removal error", err)
	}
	want := sleep
	want.Phase = recovery.Stopped
	if got, err := store.Load(sleep.Key); err != nil || got != want || checkpointSleep(got) {
		t.Fatal("removal failure lost stop", got, err)
	}

	// A later checkpoint must lose its verifier on a successful stop.
	if err := os.Remove(proof); err != nil {
		t.Fatal(err)
	}
	starting, err := store.Update(want, recovery.Starting)
	if err != nil {
		t.Fatal(err)
	}
	sleep, err = store.Update(starting, recovery.Sleeping)
	if err != nil {
		t.Fatal(err)
	}
	c.generation = sleep.Generation
	if err := o.saveCheckpoint(t.Context(), sleep, value); err != nil {
		t.Fatal(err)
	}
	requireIntact()
	if err := stopCheckpoint(t.Context(), store, sleep, proof); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(proof); !os.IsNotExist(err) {
		t.Fatal("cancelled proof still exists", err)
	}
	want.Generation = sleep.Generation
	if got, err := store.Load(sleep.Key); err != nil || got != want {
		t.Fatal("unexpected stop record", got, err)
	}
}
