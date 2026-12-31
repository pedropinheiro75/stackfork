package guest

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

// Like TestProbeAdmission, this starts no process.
func TestJobAdmission(t *testing.T) {
	budget := Budget{CPU: 500, Memory: 64 << 20, Tasks: 32}
	if _, err := NewJobSupervisor([]byte("sample"), JobImage{}); err != syscall.EINVAL {
		t.Fatal("accepted a missing image", err)
	}
	for _, mode := range []string{"job", "hello", "api", "api:peer", "status:create", "forced", ""} {
		for _, ends := range []*probeEnds{nil, new(probeEnds)} {
			if child, err := (&Supervisor{jobOnly: true}).start(mode, budget, os.Stdout, NoVolume, nil, ends); child != nil || err != syscall.EINVAL {
				t.Error("a job boot admitted another process", mode, err)
			}
		}
	}
	job := &Supervisor{jobOnly: true}
	if _, _, err := job.StartProbe(budget, os.Stdout); err != syscall.EINVAL {
		t.Error("a job boot admitted the API", err)
	}
	if _, err := job.StartWithSecret("graceful", budget, os.Stdout, []byte("secret")); err != syscall.EINVAL {
		t.Error("a job boot admitted a secret", err)
	}
	for _, s := range []*Supervisor{
		{}, {statusMode: "status:create"}, {jobOnly: true, sequence: 1}, {jobOnly: true, stopping: true},
	} {
		if _, err := s.RunJob(t.Context(), budget); err != syscall.EINVAL {
			t.Error("admitted the job in another boot or again", err)
		}
	}
	for _, mode := range []string{"job", "hello"} {
		if _, err := new(Supervisor).start(mode, budget, os.Stdout, NoVolume, nil, nil); err != syscall.EINVAL {
			t.Error("another boot admitted the job", mode, err)
		}
	}
}

// A job that failed before its launch must not get a second attempt.
func TestJobFailure(t *testing.T) {
	s := &Supervisor{jobOnly: true, changed: make(chan os.Signal, 1)}
	budget := Budget{CPU: 500, Memory: 64 << 20, Tasks: 32}
	result, err := s.RunJob(t.Context(), budget)
	if err == nil || err == syscall.EINVAL || result.Stdout != nil || result.Stderr != nil {
		t.Fatal("ran without a budget", err)
	}
	s.free = budget
	if _, err := s.RunJob(t.Context(), budget); err != syscall.EINVAL {
		t.Fatal("retried a failed job", err)
	}
}

type endedContext struct {
	name string
	ctx  context.Context
	want error
}

func endedContexts(t *testing.T) []endedContext {
	t.Helper()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	t.Cleanup(stop)
	return []endedContext{
		{"canceled", canceled, context.Canceled},
		{"expired", expired, context.DeadlineExceeded},
		{"late_timer", lateTimer{t.Context()}, context.DeadlineExceeded},
	}
}

func noResult(t *testing.T, result JobResult, err, want error) {
	t.Helper()
	if !errors.Is(err, want) || result.Stdout != nil || result.Stderr != nil || result.ExitCode != 0 {
		t.Fatalf("exit %d with %d and %d bytes: %v", result.ExitCode, len(result.Stdout), len(result.Stderr), err)
	}
}

// The supervisor has no budget, so an attempt to place the job would return
// another error. A run that ended early still uses up the boot.
func TestJobEndedBeforeLaunch(t *testing.T) {
	budget := Budget{CPU: 500, Memory: 64 << 20, Tasks: 32}
	for _, tc := range endedContexts(t) {
		t.Run(tc.name, func(t *testing.T) {
			s := &Supervisor{jobOnly: true, changed: make(chan os.Signal, 1)}
			result, err := s.RunJob(tc.ctx, budget)
			noResult(t, result, err, tc.want)
			if s.sequence != 0 || !s.stopping {
				t.Fatal("placed the job or skipped the shutdown", s.sequence, s.stopping)
			}
			if _, err := s.RunJob(t.Context(), budget); err != syscall.EINVAL {
				t.Fatal("ran the job after a canceled attempt", err)
			}
		})
	}
}

// The context can end while the cleanup of a complete run is in progress.
func TestJobEndedDuringCleanup(t *testing.T) {
	complete := JobResult{Stdout: []byte("out"), Stderr: []byte("err"), ExitCode: 43}
	for _, tc := range endedContexts(t) {
		t.Run(tc.name, func(t *testing.T) {
			s := &Supervisor{jobOnly: true, changed: make(chan os.Signal, 1)}
			result, err := s.finish(tc.ctx, complete, nil)
			noResult(t, result, err, tc.want)
			if !s.stopping {
				t.Fatal("skipped the shutdown")
			}
		})
	}
	s := &Supervisor{jobOnly: true, changed: make(chan os.Signal, 1)}
	result, err := s.finish(t.Context(), complete, nil)
	if err != nil || string(result.Stdout) != "out" || string(result.Stderr) != "err" || result.ExitCode != 43 {
		t.Fatal("dropped a complete result", err)
	}
}

// The job never reports that it started. The reason must be the canceled
// context, not the one-second limit for the readiness byte.
func TestJobCanceledBeforeReady(t *testing.T) {
	ready, send, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Close()
	defer send.Close()
	output, _ := startCapture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	timer := time.AfterFunc(20*time.Millisecond, cancel)
	defer timer.Stop()
	began := time.Now()
	result, err := new(Supervisor).follow(ctx, "job", new(Child), ready, output)
	noResult(t, result, err, context.Canceled)
	if waited := time.Since(began); waited >= time.Second {
		t.Fatal("cancellation waited for the readiness limit", waited)
	}
}
