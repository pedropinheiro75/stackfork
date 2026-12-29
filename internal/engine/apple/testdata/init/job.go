package main

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// exerciseJob runs the approved image once in a diskless boot of its own.
// Any failure here panics, so the launcher exits with an error and the host
// gets no result.
func exerciseJob(name string, trial []byte, key control.Key) {
	check(os.Remove("/" + name + "-key"))
	load, pin := guest.LoadJobImage, guest.JobPin
	if name == "hello" {
		load, pin = guest.LoadHelloImage, guest.HelloPin()
	}
	var jobKey probe.JobKey
	if len(trial) != len(jobKey) {
		panic("invalid job key")
	}
	copy(jobKey[:], trial)
	clear(trial)
	for _, name := range []string{"/phase", "/relay", "/file-keys", "/pair", "/status-trial", "/checkout", "/job-key", "/hello-key"} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			panic("unexpected input for the job boot")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	image, err := load(ctx, os.DirFS("/application"), "/")
	check(err)
	check(os.RemoveAll("/application"))
	s, err := guest.NewJobSupervisor(verifiedSample(), image)
	check(err)
	budget := guest.Budget{CPU: 500, Memory: 64 << 20, Tasks: 32}
	if _, err := s.Start("graceful", budget, os.Stdout, guest.NoVolume); err != syscall.EINVAL {
		panic("accepted a fixture in the job boot")
	}
	if _, _, err := s.StartProbe(budget, os.Stdout); err != syscall.EINVAL {
		panic("accepted the API in the job boot")
	}
	conn := acceptHost()
	check(probe.ServeJob(ctx, conn, &jobKey, pin, func(ctx context.Context) (guest.JobResult, error) {
		run, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		result, err := s.RunJob(run, budget)
		// Check the cleanup before the host can get a result.
		assertEmpty()
		if _, again := s.RunJob(run, budget); again != syscall.EINVAL {
			panic("accepted another job")
		}
		return result, err
	}))
	check(control.Serve(ctx, conn, key, func() control.Status {
		var info syscall.Sysinfo_t
		check(syscall.Sysinfo(&info))
		return control.Status{Running: uint32(s.Running()), MemoryBytes: (info.Totalram - info.Freeram) * uint64(info.Unit)}
	}))
	fmt.Println("GUEST_SHUTDOWN")
}
