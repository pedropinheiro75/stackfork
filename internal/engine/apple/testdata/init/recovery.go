package main

import (
	"crypto/sha256"
	"errors"
	"os"
	"strconv"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// The supervisor owns this directory. It is outside both volume mounts.
const controlDir = "/volumes/control"

type projectStore struct {
	store   *recovery.Store
	records map[guest.Volume]recovery.Record
}

func recoverProjects(phase string) *projectStore {
	if phase == "interrupt" {
		check(os.Mkdir(controlDir, 0700))
		syncDir("/volumes")
	}
	store, err := recovery.Open(controlDir)
	check(err)
	p := &projectStore{store: store, records: make(map[guest.Volume]recovery.Record)}
	for _, v := range []guest.Volume{guest.VolumeA, guest.VolumeB} {
		k := recovery.Key{Project: sha256.Sum256([]byte{byte(v)}), Volume: uint32(v)}
		switch phase {
		case "interrupt":
			r, err := store.Create(k)
			check(err)
			p.records[v] = r
			p.update(v, recovery.Starting)
		case "recover":
			foreign := k
			foreign.Project[0] ^= 1
			if _, err := store.Recover(foreign); !errors.Is(err, recovery.ErrInvalid) {
				panic("accepted stale volume owner")
			}
			old, err := store.Load(k)
			check(err)
			want := recovery.Ready
			if v == guest.VolumeB {
				want = recovery.Starting
			}
			if old.Phase != want {
				panic("unexpected launch record after interruption")
			}
			current, err := store.Recover(k)
			check(err)
			if current.Generation != old.Generation+1 || current.Phase != recovery.Starting {
				panic("missing recovery reservation")
			}
			if _, err := store.Update(old, recovery.Ready); !errors.Is(err, recovery.ErrStale) {
				panic("accepted stale readiness")
			}
			p.records[v] = current
		case "verify", "restore":
			r, err := store.Recover(k)
			check(err)
			want := recovery.Sleeping
			if v == guest.VolumeB {
				want = recovery.Stopped
			}
			// The source and the backup must both begin at the generation
			// committed by the recovery boot, before either job starts.
			if r.Generation != 3 {
				panic("unexpected restored generation")
			}
			if r.Phase != want {
				panic("unexpected automatic restart")
			}
			p.records[v] = r
		default:
			panic("unknown recovery phase")
		}
	}
	if phase == "verify" || phase == "restore" {
		if phase == "verify" {
			p.fullDisk()
		}
		// A simulated request can wake only the sleeping project.
		r, err := store.Wake(p.records[guest.VolumeA])
		check(err)
		if r.Generation != 4 || r.Phase != recovery.Starting {
			panic("unexpected wake reservation")
		}
		p.records[guest.VolumeA] = r
		stopped := p.records[guest.VolumeB]
		if _, err := store.Wake(stopped); !errors.Is(err, recovery.ErrNotSleeping) {
			panic("accepted wake after manual stop")
		}
		saved, err := store.Load(stopped.Key)
		check(err)
		if saved != stopped {
			panic("changed stopped peer")
		}
		// Only an explicit start can launch B to verify its data.
		p.update(guest.VolumeB, recovery.Starting)
	}
	return p
}

func (p *projectStore) update(v guest.Volume, next recovery.Phase) {
	r, err := p.store.Update(p.records[v], next)
	check(err)
	p.records[v] = r
}

// Exercise failure to create a temporary file on the disposable ext4
// disk, and failure to write it on a separate one-page filesystem.
func (p *projectStore) fullDisk() {
	const dir = controlDir + "/reservations"
	check(os.Mkdir(dir, 0700))
	var fs syscall.Statfs_t
	check(syscall.Statfs(dir, &fs))
	if fs.Ffree == 0 || fs.Ffree > 512 {
		panic("unexpected test inode count")
	}
	for i := 0; i < int(fs.Ffree); i++ {
		f, err := os.OpenFile(dir+"/"+strconv.Itoa(i), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		check(err)
		check(f.Close())
	}
	check(syscall.Statfs(dir, &fs))
	if fs.Ffree != 0 {
		panic("test still has free inodes")
	}
	expectFull(p.store, p.records[guest.VolumeA])
	check(os.RemoveAll(dir))
	syncDir(controlDir)

	const scratch = "/record-limit"
	check(os.Mkdir(scratch, 0700))
	check(syscall.Mount("tmpfs", scratch, "tmpfs", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "size=1,nr_inodes=16,mode=700"))
	s, err := recovery.Open(scratch)
	check(err)
	r, err := s.Create(p.records[guest.VolumeA].Key)
	check(err)
	check(syscall.Statfs(scratch, &fs))
	if fs.Bfree != 0 || fs.Ffree == 0 {
		panic("expected full data blocks and free inodes")
	}
	expectFull(s, r)
	check(s.Close())
	check(syscall.Unmount(scratch, 0))
	check(os.Remove(scratch))
}

func expectFull(s *recovery.Store, prev recovery.Record) {
	var err error
	if prev.Phase == recovery.Sleeping {
		_, err = s.Wake(prev)
	} else {
		_, err = s.Update(prev, recovery.Starting)
	}
	if !errors.Is(err, syscall.ENOSPC) {
		panic("expected full disk refusal")
	}
	got, err := s.Load(prev.Key)
	check(err)
	if got != prev {
		panic("lost intent on full disk")
	}
}

func (p *projectStore) stop() {
	p.update(guest.VolumeA, recovery.Sleeping)
	p.update(guest.VolumeB, recovery.Stopped)
	check(p.store.Close())
}
