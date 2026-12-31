package guest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The name stays readable until the wait, also for a program that ended at once.
func TestHelloEntered(t *testing.T) {
	path, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	// The kernel takes the name from the executed path.
	program := "hello"
	link := t.TempDir() + "/" + program
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	child := &Child{PID: cmd.Process.Pid}
	for limit := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		ended, err := child.entered(program)
		if err != nil {
			t.Fatal("refused the program", err)
		}
		if ended {
			break
		}
		if time.Now().After(limit) {
			t.Fatal("the program did not end")
		}
	}
	if ended, err := child.entered("other"); !ended || err != errJobStart {
		t.Error("accepted another program", ended, err)
	}
	cmd.Wait()
	if _, err := child.entered(program); !errors.Is(err, os.ErrNotExist) {
		t.Error("accepted a process without evidence", err)
	}
}

// Only the end of the pipe can follow a started program. Everything else, also
// the byte of the test job, refuses the run before any wait for the child.
func TestHelloReadiness(t *testing.T) {
	start := func(t *testing.T) (ready, send *os.File, output *capture) {
		t.Helper()
		ready, send, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ready.Close(); send.Close() })
		output, _ = startCapture(t)
		return ready, send, output
	}
	for _, program := range []string{helloProgram, postgresVersion, postgresInit} {
		t.Run(program, func(t *testing.T) {
			s := new(Supervisor)
			t.Run("byte", func(t *testing.T) {
				ready, send, output := start(t)
				if _, err := send.Write([]byte{1}); err != nil {
					t.Fatal(err)
				}
				send.Close()
				result, err := s.follow(t.Context(), program, new(Child), ready, output)
				noResult(t, result, err, errJobStart)
			})
			t.Run("open", func(t *testing.T) {
				ready, _, output := start(t)
				result, err := s.follow(t.Context(), program, new(Child), ready, output)
				noResult(t, result, err, errJobStart)
			})
			t.Run("canceled", func(t *testing.T) {
				ready, _, output := start(t)
				ctx, cancel := context.WithCancel(t.Context())
				defer time.AfterFunc(20*time.Millisecond, cancel).Stop()
				result, err := s.follow(ctx, program, new(Child), ready, output)
				noResult(t, result, err, context.Canceled)
			})
		})
	}
	// The end of the pipe alone gives no result for the test job.
	t.Run("job", func(t *testing.T) {
		ready, send, output := start(t)
		send.Close()
		result, err := new(Supervisor).follow(t.Context(), "job", new(Child), ready, output)
		noResult(t, result, err, errJobStart)
	})
}
