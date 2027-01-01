package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// These four names select only the built-in storage probe. No package
// program, host path or caller-supplied command runs in this profile.
func postgresOwner(mode string) (owner string, create bool) {
	switch mode {
	case "pg-a-create":
		return "a", true
	case "pg-b-create":
		return "b", true
	case "pg-a-reopen":
		return "a", false
	case "pg-b-reopen":
		return "b", false
	}
	return "", false
}

func exerciseOwners(create bool, h guest.PostgresHandoff) {
	// An admitted request reaches the missing readiness pipe in place.
	// Refuse storage modes before allocating a job or touching the disk.
	for _, mode := range []string{"pg-a-create", "pg-a-reopen", "pg-b-create", "pg-b-reopen"} {
		for _, v := range []guest.Volume{guest.NoVolume, guest.VolumeA, guest.VolumeB} {
			if _, err := new(guest.Supervisor).Start(mode, guest.Budget{}, nil, v); err != syscall.EINVAL {
				panic("ordinary supervisor admitted a storage probe")
			}
		}
	}
	s, err := guest.NewPostgresStorageSupervisor(create)
	check(err)
	budget := guest.Budget{CPU: 500, Memory: 64 << 20, Tasks: 32}
	phase := "reopen"
	if create {
		phase = "create"
	}
	checkStorageAdmission(s, phase)
	checkSetup(s, budget, create)
	if create {
		for _, mode := range []string{"pg-check-ordinary", "pg-check-version", "pg-check-suffix", "pg-check-null"} {
			for _, v := range []guest.Volume{guest.VolumeA, guest.VolumeB} {
				if _, err := s.Start(mode, budget, nil, v); err != syscall.EINVAL {
					panic("admitted disk on policy check")
				}
			}
			checkStorageJob(s, func(w *os.File) (*guest.Child, error) {
				return s.Start(mode, budget, w, guest.NoVolume)
			}, 2*time.Second, nil)
		}
	}
	if create {
		if _, err := s.StartPostgresReopenProbe(budget, os.Stdout, h); err != syscall.EINVAL {
			panic("admitted reopen on create")
		}
	} else {
		var digest [32]byte
		checkStorageJob(s, func(w *os.File) (*guest.Child, error) {
			return s.StartPostgresSessionProbe(budget, w, h)
		}, 8*time.Second, digest[:])
		fmt.Printf("PG_ROW %s %x\n", sessionAction, digest)
		assertEmpty()
		if _, err := s.StartPostgresSessionProbe(budget, os.Stdout, h); err != syscall.EINVAL {
			panic("admitted a second session")
		}
		checkReopen(s, budget, h)
	}
	launch := func(v guest.Volume, w *os.File) (*guest.Child, error) {
		if v == guest.VolumeB {
			return s.Start("pg-b-"+phase, budget, w, v)
		}
		if create {
			return s.Start("pg-a-create", budget, w, v)
		}
		return s.StartPostgresReopenProbe(budget, w, h)
	}
	start := func(v guest.Volume) *guest.Child {
		r, w, err := os.Pipe()
		check(err)
		defer r.Close()
		child, err := launch(v, w)
		check(w.Close())
		check(err)
		check(r.SetReadDeadline(time.Now().Add(2 * time.Second)))
		var ready [1]byte
		_, err = io.ReadFull(r, ready[:])
		check(err)
		if ready[0] != 1 || child.UID != 2_000_000+uint32(v) {
			panic("wrong PostgreSQL storage owner")
		}
		return child
	}
	a := start(guest.VolumeA)
	b := start(guest.VolumeB)
	assertPeers(a, b)
	if _, err := launch(guest.VolumeA, os.Stdout); !errors.Is(err, syscall.EWOULDBLOCK) {
		panic("missing exclusive storage lease")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	check(s.Shutdown(ctx, time.Second))
	for _, c := range []*guest.Child{a, b} {
		if !c.Status.Exited() || c.Status.ExitStatus() != 0 || c.OOMKills != 0 {
			panic("storage probe did not stop cleanly")
		}
	}
	assertEmpty()
}

// Both live jobs use the same exclusive key. Each holds its segment
// until shutdown so the second creation needs a different IPC namespace.
const segmentFlags = 01000 | 02000 | 0600 // IPC_CREAT | IPC_EXCL | owner read/write

func probeOwner(owner string, create bool) {
	checkSecret(false)
	for _, name := range []string{"/volumes", "/proc", "/sys", "/dev", "/postgres-id", "/boot-key"} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			panic("guest path visible to storage probe")
		}
	}
	var fs syscall.Statfs_t
	check(syscall.Statfs("/data", &fs))
	const flags = syscall.MS_NOEXEC | syscall.MS_NODEV | syscall.MS_NOSUID
	if fs.Flags&flags != flags || fs.Flags&syscall.MS_RDONLY != 0 {
		panic("unexpected data mount")
	}
	if owner == "a" {
		expect("/data/setup", "prepared")
	} else if _, err := os.Lstat("/data/setup"); !os.IsNotExist(err) {
		panic("other owner can see setup")
	} else if _, err := os.Lstat(sessionRow); !os.IsNotExist(err) {
		panic("other owner can see the session row")
	}
	if create {
		if _, err := os.Lstat("/data/value"); !os.IsNotExist(err) {
			panic("storage probe would replace a value")
		}
		stage("/data", owner)
		commit("/data")
	}
	var st syscall.Stat_t
	check(syscall.Lstat("/data/value", &st))
	if st.Mode != syscall.S_IFREG|0600 || st.Uid != 1001 || st.Gid != 1001 || st.Nlink != 1 || st.Size != int64(len(owner)) {
		panic("unexpected saved data owner")
	}
	expect("/data/value", owner)

	id, _, errno := syscall.Syscall(syscall.SYS_SHMGET, 17, 4096, segmentFlags)
	if errno != 0 {
		panic(errno)
	}
	addr, _, errno := syscall.Syscall(syscall.SYS_SHMAT, id, 0, 0)
	if errno != 0 {
		panic(errno)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	_, err := syscall.Write(3, []byte{1})
	check(err)
	select {
	case <-stop:
	case <-time.After(10 * time.Second):
		panic("storage probe timed out")
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_SHMDT, addr, 0, 0); errno != 0 {
		panic(errno)
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_SHMCTL, id, 0, 0); errno != 0 { // IPC_RMID
		panic(errno)
	}
}

func checkStorageAdmission(s *guest.Supervisor, phase string) {
	for _, mode := range []string{"pg-a-create", "pg-a-reopen", "pg-b-create", "pg-b-reopen", "pg-a-create:extra", "pg-session", "pg-session:extra", "pg-session-child", "forced"} {
		for _, v := range []guest.Volume{guest.NoVolume, guest.VolumeA, guest.VolumeB} {
			if phase == "create" && mode == "pg-a-create" && v == guest.VolumeA || mode == "pg-b-"+phase && v == guest.VolumeB {
				continue
			}
			if _, err := s.Start(mode, guest.Budget{}, nil, v); err != syscall.EINVAL {
				panic("unexpected storage admission")
			}
		}
	}
	if _, err := s.StartWithSecret("pg-check-version", guest.Budget{}, nil, []byte("test")); err != syscall.EINVAL {
		panic("admitted secret on policy check")
	}
}

const sessionFailure = 2

// Each job must acknowledge completion before exiting. A bootstrap
// failure or an early exit without a check cannot count as success.
func checkStorageJob(s *guest.Supervisor, start func(*os.File) (*guest.Child, error), timeout time.Duration, payload []byte) {
	r, w, err := os.Pipe()
	check(err)
	defer r.Close()
	child, err := start(w)
	check(w.Close())
	check(err)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	check(r.SetReadDeadline(deadline))
	var ready [1]byte
	_, err = io.ReadFull(r, ready[:])
	check(err)
	if ready[0] == 1 {
		_, err = io.ReadFull(r, payload)
		check(err)
		if n, err := r.Read(make([]byte, 1)); n != 0 || err != io.EOF {
			panic("unexpected storage reply")
		}
	}
	if ready[0] == sessionFailure {
		detail, readErr := io.ReadAll(io.LimitReader(r, 1281))
		if readErr == nil && len(detail) > 0 && len(detail) <= 1280 {
			// Encode before the failure marker so even a split console
			// read cannot interpret diagnostic text as a boot result.
			fmt.Printf("PG_SESSION %x\n", detail)
		}
	}
	for s.Running() != 0 {
		select {
		case <-s.Changed():
			_, err = s.Reap(ctx)
			check(err)
		case <-ctx.Done():
			panic("storage job timed out")
		}
	}
	if ready[0] != 1 || !child.Status.Exited() || child.Status.ExitStatus() != 0 || child.OOMKills != 0 {
		panic("storage job failed")
	}
}
