package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"os"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// The host supplies the same random ID on both boots. Derive the inert
// control bytes from it so the expected value never comes from the disk.
func exercisePostgresHandoff(store *recovery.Store, id [32]byte, create bool) {
	seed := sha256.Sum256(id[:])
	data := bytes.Repeat(seed[:], 8192/len(seed))
	want := recovery.Record{Key: postgresKey(id, guest.VolumeA), Generation: 1, Phase: recovery.Stopped}
	digest := sha256.Sum256(data)
	volume, err := os.OpenRoot("/volumes/a")
	check(err)

	lease, err := lockPostgresVolume(volume)
	check(err)
	if _, err := lockPostgresVolume(volume); !errors.Is(err, syscall.EWOULDBLOCK) {
		panic("second PostgreSQL lease did not conflict")
	}
	if create {
		seedPostgresMarkers(volume, data)
	}

	// Use the real store and markers for every comparison. Vary one
	// expectation at a time, including the other valid owner on this disk.
	verify := func(record recovery.Record, control [32]byte) error {
		got, err := store.Load(postgresKey(id, guest.VolumeA))
		if err != nil {
			return err
		}
		if got != record {
			return recovery.ErrInvalid
		}
		actual, err := guest.PostgresControlDigest(volume)
		if err != nil {
			return err
		}
		if actual != control {
			return recovery.ErrInvalid
		}
		return nil
	}
	for _, change := range []func(*recovery.Record){
		func(r *recovery.Record) { r.Key = postgresKey(id, guest.VolumeB) },
		func(r *recovery.Record) { r.Project[0] ^= 1 },
		func(r *recovery.Record) { r.Generation++ },
		func(r *recovery.Record) { r.Phase = recovery.Ready },
	} {
		other := want
		change(&other)
		if !errors.Is(verify(other, digest), recovery.ErrInvalid) {
			panic("accepted a different PostgreSQL owner or state")
		}
	}
	wrong := digest
	wrong[0] ^= 1
	if !errors.Is(verify(want, wrong), recovery.ErrInvalid) {
		panic("accepted a different PostgreSQL control digest")
	}
	check(verify(want, digest))
	check(lease.Close())
	check(volume.Close())
}

func lockPostgresVolume(volume *os.Root) (*os.File, error) {
	dir, err := volume.Open(".")
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

// PID 1 writes only on the fresh disk, after both storage jobs have exited.
// Match the outer ID of the first volume without changing the job policy.
func seedPostgresMarkers(volume *os.Root, control []byte) {
	const owner = 2_000_001
	for _, dir := range []string{"cluster", "cluster/global"} {
		check(volume.Mkdir(dir, 0700))
		check(volume.Chown(dir, owner, owner))
	}
	write := func(name string, data []byte) {
		f, err := volume.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		check(err)
		_, err = f.Write(data)
		check(err)
		check(f.Chown(owner, owner))
		check(f.Sync())
		check(f.Close())
	}
	write("cluster/PG_VERSION", []byte("17\n"))
	write("cluster/global/pg_control", control)
	for _, name := range []string{"cluster/global", "cluster", "."} {
		dir, err := volume.Open(name)
		check(err)
		check(dir.Sync())
		check(dir.Close())
	}
}
