package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// This isolated trial has no relay, host file delivery or checkout launch.
// Only the pinned program sees the contents of the private value file.
func exerciseStatus(mode string, key control.Key) {
	ctx := context.Background()
	data, err := os.ReadFile("/status-trial")
	check(err)
	check(os.Remove("/status-trial"))
	if len(data) != 64+len(mode) || string(data[64:]) != mode || [32]byte(data) == ([32]byte{}) {
		panic("invalid status trial")
	}
	record := string(data[32:64])
	expected, err := buildstatus.ParseRecord(record)
	check(err)
	image, err := guest.LoadStatusImage(ctx, os.DirFS("/application"), "/")
	check(err)
	check(os.RemoveAll("/application"))
	s, err := guest.NewStatusSupervisor(verifiedSample(), image, mode, expected)
	check(err)

	// Keep the trial binding outside the job's mount. It survives a copy
	// of the stopped disk and does not contain the result itself.
	identity := sha256.Sum256(append(data[:64:64], guest.StatusPin...))
	const dir = "/volumes/status"
	const value = "/volumes/a/value"
	mountDisk()
	var saved os.FileInfo
	if mode == "status:create" {
		entries, err := os.ReadDir("/volumes")
		check(err)
		if len(entries) != 1 || entries[0].Name() != "lost+found" || !entries[0].IsDir() {
			panic("expected fresh status disk")
		}
		check(guest.VolumeA.Create())
		check(os.Mkdir(dir, 0700))
		stage(dir, string(identity[:]))
		commit(dir)
		syncDir("/volumes")
	} else {
		expect(dir+"/value", string(identity[:]))
		saved, err = os.Lstat(value)
		check(err)
	}
	volumeLimits(mode == "status:create", "/volumes/a")
	budget := guest.Budget{CPU: 500, Memory: 64 << 20, Tasks: 32}
	if _, _, err := s.StartCheckoutProbe(budget, os.Stdout, true); err != syscall.EINVAL {
		panic("accepted API in status supervisor")
	}
	if _, err := s.Start(mode, budget, os.Stdout, guest.VolumeA); err != syscall.EINVAL {
		panic("accepted status without pipes")
	}
	if _, err := s.StartWithSecret(mode, budget, os.Stdout, []byte{1}); err != syscall.EINVAL {
		panic("accepted secret in status supervisor")
	}
	r, w, err := os.Pipe()
	check(err)
	job, pipes, err := s.StartStatusProbe(budget, w)
	check(w.Close())
	check(err)
	check(r.SetReadDeadline(time.Now().Add(time.Second)))
	var ready [1]byte
	_, err = io.ReadFull(r, ready[:])
	check(err)
	check(r.Close())
	if ready[0] != 1 || job.UID != 2_000_001 {
		panic("status job not ready")
	}
	if _, _, err := s.StartStatusProbe(budget, os.Stdout); err != syscall.EINVAL {
		panic("accepted another status launch")
	}
	_, err = pipes[2].Exchange(ctx, challenge())
	check(err)
	if saved == nil {
		_, err = pipes[0].Exchange(ctx, record)
		check(err)
	} else if _, err := pipes[0].Exchange(ctx, record); err != os.ErrClosed {
		panic("status writer on read boot")
	}
	count := 1
	if mode == "status:restore" {
		count = buildstatus.SeriesLimit
	}
	for range count {
		token := challenge()
		body, err := pipes[1].Exchange(ctx, token)
		check(err)
		got, err := buildstatus.ParseReply(body, token)
		check(err)
		if got != expected {
			panic("unexpected saved build")
		}
	}
	if _, err := pipes[1].Exchange(ctx, challenge()); err != os.ErrClosed {
		panic("unexpected extra status read")
	}

	err = control.Serve(ctx, acceptHost(), key, func() control.Status {
		exe, err := os.Stat(fmt.Sprintf("/proc/%d/exe", job.PID))
		check(err)
		program, err := os.Stat(fmt.Sprintf("/proc/%d/root/status", job.PID))
		check(err)
		if !os.SameFile(exe, program) || s.Running() != 1 {
			panic("missing status program")
		}
		var info syscall.Sysinfo_t
		check(syscall.Sysinfo(&info))
		return control.Status{Running: 1, MemoryBytes: (info.Totalram - info.Freeram) * uint64(info.Unit)}
	})
	stop, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	check(s.Shutdown(stop, 100*time.Millisecond))
	check(err)
	if job.Status.Signal() != syscall.SIGKILL {
		panic("unexpected status job exit")
	}
	assertEmpty()
	current, err := os.Lstat(value)
	check(err)
	if !current.Mode().IsRegular() || current.Size() != buildstatus.RecordSize {
		panic("invalid status file")
	}
	if saved != nil && (!os.SameFile(saved, current) || saved.ModTime() != current.ModTime() ||
		saved.Sys().(*syscall.Stat_t).Ctim != current.Sys().(*syscall.Stat_t).Ctim) {
		panic("read changed status file")
	}
	if _, err := os.Lstat("/volumes/a/pending"); !os.IsNotExist(err) {
		panic("pending build record")
	}
	check(syscall.Unmount("/volumes", 0))
	fmt.Println("GUEST_VOLUME_" + mode)
}
