package main

import (
	"context"
	"os"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

func checkSetup(s *guest.Supervisor, budget guest.Budget, create bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if create {
		result, err := s.RunPostgresSetupProbe(ctx, budget)
		check(err)
		if result.ExitCode != 0 || string(result.Stdout) != "child exited" || string(result.Stderr) != "marker synced" {
			panic("unexpected setup result")
		}
		assertEmpty()
	}
	if _, err := s.RunPostgresSetupProbe(ctx, budget); err != syscall.EINVAL {
		panic("admitted setup again")
	}
}

// The child inherits the readiness pipe. Only it can confirm entry after
// exec. The parent reports success only after collecting its exit status.
func runSetupChild() {
	assertOutputPipes()
	if _, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); err != syscall.EPERM {
		panic("unexpected wait options")
	}
	pid, err := syscall.ForkExec("/init", []string{"/init", "fixture", "pg-setup-child"}, &syscall.ProcAttr{
		Env:   []string{"GOMAXPROCS=1"},
		Files: []uintptr{0, 1, 2, 3},
	})
	check(err)
	check(syscall.Close(3))
	var status syscall.WaitStatus
	for {
		got, err := syscall.Wait4(pid, &status, 0, nil)
		if err == syscall.EINTR {
			continue
		}
		check(err)
		if got != pid || !status.Exited() || status.ExitStatus() != 0 {
			panic("setup child failed")
		}
		break
	}
	_, err = os.Stdout.WriteString("child exited")
	check(err)
}

func writeSetupMarker() {
	if os.Getpid() <= 1 || os.Getppid() != 1 {
		panic("unexpected setup child")
	}
	checkSecret(false)
	assertOutputPipes()
	assertSharedMemoryDenied()
	_, err := syscall.Write(3, []byte{1})
	check(err)
	check(syscall.Close(3))
	null, err := os.OpenFile("/dev/null", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0666)
	check(err)
	_, err = null.WriteString("discard")
	check(err)
	check(null.Close())
	f, err := os.OpenFile("/data/setup", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	check(err)
	_, err = f.WriteString("prepared")
	check(err)
	check(f.Sync())
	check(f.Close())
	syncDir("/data")
	_, err = os.Stderr.WriteString("marker synced")
	check(err)
}
