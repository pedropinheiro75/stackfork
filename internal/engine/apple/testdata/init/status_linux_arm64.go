package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// The trial key stays in init and belongs to this boot alone.
// Only the pinned program sees the contents of the private value file.
func exerciseStatus(mode string, key control.Key) {
	ctx := context.Background()
	data, err := os.ReadFile("/status-trial")
	check(err)
	check(os.Remove("/status-trial"))
	if len(data) != 96+len(mode) || string(data[96:]) != mode || [32]byte(data[32:]) == ([32]byte{}) {
		panic("invalid status trial")
	}
	relayKey := relay.Key(data)
	clear(data[:32])
	data = data[32:]
	if relayKey == (relay.Key{}) {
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
	if saved != nil {
		if _, err := pipes[0].Exchange(ctx, record); err != os.ErrClosed {
			panic("status writer on read boot")
		}
	}
	link, err := probe.OpenStatus(mode, identity, acceptHost(), relay.Guest, relayKey)
	clear(relayKey[:])
	check(err)
	var done chan error
	err = control.Serve(ctx, link, key, func() control.Status {
		exe, err := os.Stat(fmt.Sprintf("/proc/%d/exe", job.PID))
		check(err)
		program, err := os.Stat(fmt.Sprintf("/proc/%d/root/status", job.PID))
		check(err)
		if !os.SameFile(exe, program) || s.Running() != 1 {
			panic("missing status program")
		}
		var info syscall.Sysinfo_t
		check(syscall.Sysinfo(&info))
		// The first callback follows an authenticated status request.
		// Keep the control stream available while the job answers.
		if done == nil {
			done = make(chan error, 1)
			go func() {
				err := serveStatus(ctx, link, mode, pipes)
				if err != nil {
					link.Close()
				}
				done <- err
			}()
		}
		return control.Status{Running: 1, MemoryBytes: (info.Totalram - info.Freeram) * uint64(info.Unit)}
	})
	if done != nil {
		err = errors.Join(err, <-done)
	}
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

// The supervisor checks the full response against the pinned record
// before sending it to the host. Only create can use the write slot.
func serveStatus(ctx context.Context, link *relay.Link, mode string, pipes *[3]*guest.Probe) error {
	respond := func(slot byte) error {
		return link.Respond(ctx, slot, func(ctx context.Context, request []byte) ([]byte, error) {
			return pipes[slot-1].Exchange(ctx, string(request))
		})
	}
	if mode == "status:create" {
		if err := respond(1); err != nil {
			return err
		}
	}
	count := 1
	if mode == "status:restore" {
		count = buildstatus.SeriesLimit
	}
	for range count {
		if err := respond(2); err != nil {
			return err
		}
	}
	if _, err := pipes[1].Exchange(ctx, challenge()); err != os.ErrClosed {
		return os.ErrInvalid
	}
	return nil
}
