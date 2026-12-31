package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

const (
	postgresKiB    = 192 * 1024
	postgresInodes = 4096
)

// Each disk gets a fresh identity from the test. The guest never derives it
// from the disk it is about to admit. Boot keys change on every launch.
func exercisePostgresDisk(phase string) {
	id, err := os.ReadFile("/postgres-id")
	check(err)
	if len(id) != 32 || [32]byte(id) == [32]byte{} {
		panic("missing PostgreSQL disk identity")
	}
	check(os.Remove("/postgres-id"))
	mountTestDisk("sf-pg17-volume", "1048576")
	create := phase == "postgres-create"
	store, err := postgresDisk(create, [32]byte(id))
	if phase == "postgres-foreign" {
		if !errors.Is(err, recovery.ErrInvalid) {
			panic("expected a foreign PostgreSQL identity")
		}
	} else {
		check(err)
		if create {
			exerciseOwners(true)
		}
		exercisePostgresHandoff(store, [32]byte(id), create)
		if !create {
			exerciseOwners(false)
		}
	}
	check(store.Close())
	check(syscall.Unmount("/volumes", 0))
	fmt.Println("GUEST_VOLUME_" + phase)
}

// Run in PID 1 before any jobs. A failed setup ends this boot. Discard a
// partially provisioned disk instead of creating missing state on reopen.
// The caller closes the store even when loading an owner record fails.
func postgresDisk(create bool, id [32]byte) (*recovery.Store, error) {
	var fs syscall.Statfs_t
	check(syscall.Statfs("/volumes", &fs))
	const flags = syscall.MS_NOEXEC | syscall.MS_NODEV | syscall.MS_NOSUID
	if fs.Type != 0xef53 || fs.Flags&flags != flags || fs.Flags&syscall.MS_RDONLY != 0 ||
		fs.Bsize != 4096 || fs.Blocks < 120*1024 || fs.Files != 16384 {
		panic("unexpected PostgreSQL filesystem")
	}
	var root syscall.Stat_t
	check(syscall.Lstat("/volumes", &root))
	if root.Uid != 0 || root.Gid != 0 || root.Mode&0022 != 0 {
		panic("unexpected PostgreSQL disk owner")
	}
	owners := [...]guest.Volume{guest.VolumeA, guest.VolumeB}
	if create {
		entries, err := os.ReadDir("/volumes")
		check(err)
		if len(entries) != 1 || entries[0].Name() != "lost+found" || !entries[0].IsDir() {
			panic("expected an unused PostgreSQL disk")
		}
		lost, err := os.ReadDir("/volumes/lost+found")
		check(err)
		if len(lost) != 0 {
			panic("unexpected recovered files")
		}
		for _, v := range owners {
			check(v.Create())
		}
		check(os.Mkdir(controlDir, 0700))
		syncDir("/volumes")
	}
	dirs := []string{"/volumes/a", "/volumes/b"}
	for i, dir := range dirs {
		var st syscall.Stat_t
		check(syscall.Lstat(dir, &st))
		if st.Mode != syscall.S_IFDIR|0700 || st.Uid != 2_000_001+uint32(i) || st.Gid != st.Uid {
			panic("unexpected PostgreSQL volume owner")
		}
	}
	checkVolumeLimits(create, postgresKiB, postgresInodes, dirs...)
	store, err := recovery.OpenCommitted(controlDir)
	check(err)
	for _, v := range owners {
		key := postgresKey(id, v)
		if create {
			_, err := store.Create(key)
			check(err)
		}
		r, err := store.Load(key)
		if err != nil {
			return store, err
		}
		if r.Generation != 1 || r.Phase != recovery.Stopped {
			panic("unexpected PostgreSQL launch state")
		}
		foreign := id
		foreign[0] ^= 1
		if _, err := store.Load(postgresKey(foreign, v)); !errors.Is(err, recovery.ErrInvalid) {
			panic("accepted another PostgreSQL disk")
		}
	}
	return store, nil
}

func postgresKey(id [32]byte, v guest.Volume) recovery.Key {
	profile := fmt.Sprintf("pg17:512:%d:%d:%s:%x:%d", postgresKiB, postgresInodes, guest.PostgresManifest, id, v)
	return recovery.Key{Project: sha256.Sum256([]byte(profile)), Volume: uint32(v)}
}
