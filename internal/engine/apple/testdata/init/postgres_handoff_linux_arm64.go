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
	h := guest.PostgresHandoff{
		Store: store, Control: sha256.Sum256(data),
		A: postgresKey(id, guest.VolumeA), B: postgresKey(id, guest.VolumeB),
	}
	exerciseOwners(create, h)

	// Reacquire A after shutdown. Only the first boot can write markers.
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

	for _, key := range []recovery.Key{h.A, h.B} {
		got, err := store.Load(key)
		check(err)
		if got.Generation != 1 || got.Phase != recovery.Stopped {
			panic("storage probe changed the owner state")
		}
	}
	actual, err := guest.PostgresControlDigest(volume)
	check(err)
	if actual != h.Control {
		panic("unexpected stopped PostgreSQL control digest")
	}
	check(lease.Close())
	check(volume.Close())
}

// Run the same launch path as the real reopen. A failed attempt must
// leave no job behind and release the lease for the next attempt.
func checkReopen(s *guest.Supervisor, budget guest.Budget, h guest.PostgresHandoff) {
	reject := func(bad guest.PostgresHandoff, want error) {
		child, err := s.StartPostgresReopenProbe(budget, os.Stdout, bad)
		if child != nil || !errors.Is(err, want) || s.Running() != 0 {
			panic("unexpected PostgreSQL reopen admission")
		}
		assertEmpty()
	}
	volume, err := os.OpenRoot("/volumes/a")
	check(err)
	lease, err := lockPostgresVolume(volume)
	check(err)
	reject(h, syscall.EWOULDBLOCK)
	check(lease.Close())
	check(volume.Close())

	bad := h
	bad.Store = nil
	reject(bad, syscall.EINVAL)
	bad = h
	bad.A, bad.B = h.B, h.A
	reject(bad, syscall.EINVAL)
	bad = h
	bad.A.Project = h.B.Project
	reject(bad, recovery.ErrInvalid)
	bad = h
	bad.B.Project = h.A.Project
	reject(bad, recovery.ErrInvalid)
	bad = h
	bad.Control[0] ^= 1
	reject(bad, recovery.ErrInvalid)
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
		if name == "cluster/global/pg_control" {
			if _, err := guest.PostgresControlDigest(volume); err == nil {
				panic("accepted a root-owned PostgreSQL control file")
			}
		}
		check(f.Chown(owner, owner))
		check(f.Sync())
		check(f.Close())
	}
	write("cluster/PG_VERSION", []byte("17\n"))
	write("cluster/global/pg_control", control)
	write("cluster/postmaster.pid", []byte("1\n"))
	if _, err := guest.PostgresControlDigest(volume); err == nil {
		panic("accepted a PostgreSQL PID file")
	}
	check(volume.Remove("cluster/postmaster.pid"))
	for _, name := range []string{"cluster/global", "cluster", "."} {
		dir, err := volume.Open(name)
		check(err)
		check(dir.Sync())
		check(dir.Close())
	}
}
