package guest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"
)

var (
	errJobStart = errors.New("guest job did not start")
	errJobExit  = errors.New("guest job did not exit on its own")
)

// NewJobSupervisor admits one run of the approved image in this boot and
// no other process.
func NewJobSupervisor(sample []byte, image JobImage) (*Supervisor, error) {
	if len(image.program) == 0 {
		return nil, syscall.EINVAL
	}
	s, err := newSupervisor(sample, Application{}, StatusImage{}, image)
	if err != nil {
		return nil, err
	}
	s.jobOnly, s.program = true, image.name
	return s, nil
}

// RunJob runs the approved image once and returns what it wrote and how it
// exited. The job reads /dev/null and writes to two private pipes. It gets
// no caller arguments, secret or disk. RunJob shuts the supervisor down, so
// a run that was canceled before its launch also uses up the boot. It returns
// a result only if the job exited on its own, both streams ended, no process,
// group or mount is left, and ctx still allows it after the cleanup.
func (s *Supervisor) RunJob(ctx context.Context, budget Budget) (result JobResult, err error) {
	if !s.jobOnly || s.program == postgresInit || s.stopping || s.sequence != 0 {
		return JobResult{}, syscall.EINVAL
	}
	defer func() { result, err = s.finish(ctx, result, err) }()
	return s.runJob(ctx, budget, s.program, NoVolume)
}

// The caller admits the program and volume together and owns shutdown.
func (s *Supervisor) runJob(ctx context.Context, budget Budget, program string, volume Volume) (JobResult, error) {
	if err := contextErr(ctx); err != nil {
		return JobResult{}, err
	}
	ready, send, err := os.Pipe()
	if err != nil {
		return JobResult{}, err
	}
	defer ready.Close()
	output, ends, err := outputPipes()
	if err != nil {
		return JobResult{}, errors.Join(err, send.Close())
	}
	defer output.stop()
	child, err := s.place(program, budget, send, volume, nil, nil, ends, nil)
	// From here on only the job may hold a write end.
	if err := errors.Join(err, send.Close(), ends.close()); err != nil {
		return JobResult{}, err
	}
	return s.follow(ctx, program, child, ready, output)
}

// finish shuts the supervisor down and drops the result on any error. The run
// can also be canceled or expire during the cleanup, so check ctx after it.
func (s *Supervisor) finish(ctx context.Context, result JobResult, err error) (JobResult, error) {
	// A canceled run still needs its cleanup, so don't use ctx for it.
	stop, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err = errors.Join(err, s.Shutdown(stop, 0))
	if err == nil {
		err = contextErr(ctx)
	}
	if err != nil {
		return JobResult{}, err
	}
	return result, nil
}

func (s *Supervisor) follow(ctx context.Context, program string, child *Child, ready *os.File, output *capture) (JobResult, error) {
	// The bootstrap can also write to the output pipes if it fails. Only the
	// test job sends this byte, so without it nothing counts as its output.
	// hello-world never sends one. See entered.
	if err := ready.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		return JobResult{}, err
	}
	// Cancellation ends the read early. Register it after the deadline above,
	// which would otherwise replace the earlier one.
	stop := context.AfterFunc(ctx, func() { ready.SetReadDeadline(time.Now()) })
	defer stop()
	var started [1]byte
	_, err := io.ReadFull(ready, started[:])
	valid := err == nil && started[0] == 1
	// Stock binaries close the readiness pipe on exec. Match the final
	// kernel name too, since a failed bootstrap closes the same pipe.
	var executable string
	switch program {
	case helloProgram:
		executable = helloProgram
	case postgresVersion:
		executable = "postgres"
	case postgresInit:
		executable = "initdb"
	}
	if executable != "" {
		valid = err == io.EOF
	}
	if !valid {
		if err := contextErr(ctx); err != nil {
			return JobResult{}, err
		}
		return JobResult{}, errJobStart
	}
	for s.Running() != 0 {
		select {
		case <-ctx.Done():
			return JobResult{}, ctx.Err()
		case <-output.failed:
			return JobResult{}, errOutput
		case <-s.changed:
			if executable != "" {
				if ended, err := child.entered(executable); err != nil {
					return JobResult{}, err
				} else if !ended {
					continue
				}
			}
			// This also kills the group and removes it, so no descendant
			// can keep a stream open.
			if _, err := s.Reap(ctx); err != nil {
				return JobResult{}, err
			}
		}
	}
	if !child.Status.Exited() || child.OOMKills != 0 {
		if program == postgresInit {
			return JobResult{}, fmt.Errorf("%w (status=%d oom_kills=%d)", errJobExit, child.Status, child.OOMKills)
		}
		return JobResult{}, errJobExit
	}
	end, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	stdout, stderr, err := output.wait(end)
	if err != nil {
		return JobResult{}, err
	}
	return JobResult{Stdout: stdout, Stderr: stderr, ExitCode: uint8(child.Status.ExitStatus())}, nil
}
