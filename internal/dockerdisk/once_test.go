package dockerdisk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// box is a docker that makes a container (the file $BOX), and removes it when it ends. One that
// is stopped in between leaves it there. The word "gate" waits for the test to open it.
func box(t *testing.T, script string) (made string, open func()) {
	t.Helper()
	dir := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(dir, "docker"), "#!/bin/sh\n"+
		`gate() { i=0; while [ ! -e "$BOX.open" ] && [ $i -lt 1000 ]; do i=$((i+1)); sleep 0.02; done; }`+"\n"+script+"\n")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	made = filepath.Join(dir, "made")
	t.Setenv("BOX", made)
	return made, func() { os.WriteFile(made+".open", nil, 0o600) }
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal(what)
		}
	}
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// The dashboard closes while Docker makes the container.
func TestRunOnceLetsTheClientEnd(t *testing.T) {
	defer func(d time.Duration) { grace = d }(grace)
	grace = 20 * time.Second
	made, open := box(t, `echo "$*" >"$BOX.args"; touch "$BOX"; gate; echo answer; rm "$BOX"`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	left := make(chan bool, 1)
	go func() {
		RunOnce(ctx, time.Minute, "alpine", "true") //nolint:errcheck // nobody reads it any more
		left <- exists(made)
	}()
	waitFor(t, "no container", func() bool { return exists(made) })
	cancel()
	time.Sleep(50 * time.Millisecond)
	open()
	if <-left {
		t.Error("the container is still there when it returns")
	}
	began := time.Now()
	out, err := RunOnce(context.Background(), time.Minute, "--network", "none", "alpine", "true")
	args, _ := os.ReadFile(made + ".args")
	if string(out) != "answer\n" || err != nil || strings.TrimSpace(string(args)) != "run --rm --network none alpine true" || time.Since(began) >= grace {
		t.Errorf("%q %v after %s, asked %q", out, err, time.Since(began), args)
	}
}

// Stackfork is stopped while Docker makes the container. The client has a warning to write
// after that, and nobody reads it.
func TestRunOnceOutlivesStackfork(t *testing.T) {
	if os.Getenv("BOX_CALLER") != "" { // this is stackfork
		go RunOnce(context.Background(), time.Minute, "alpine") //nolint:errcheck // it ends before that
		waitFor(t, "no container", func() bool { return exists(os.Getenv("BOX")) })
		os.Exit(0)
	}
	if runtime.GOOS == "windows" {
		t.Skip("docker goes on there when nobody reads its pipe, but the sh of this one does not")
	}
	made, open := box(t, `touch "$BOX"; gate; echo "WARNING: no swap" >&2; echo "WARNING: no swap"; rm "$BOX"`)
	caller := exec.Command(os.Args[0], "-test.run=^TestRunOnceOutlivesStackfork$")
	caller.Env = append(os.Environ(), "BOX_CALLER=1")
	if err := caller.Run(); err != nil || !exists(made) {
		t.Fatalf("%v, a container: %v", err, exists(made))
	}
	open()
	waitFor(t, "the client was stopped, and its container is still there", func() bool { return !exists(made) })
}

// Nothing begins for a caller that is gone, and a client that hangs does not stay for ever.
func TestRunOnceEnds(t *testing.T) {
	defer func(d time.Duration) { grace = d }(grace)
	grace = 300 * time.Millisecond
	made, _ := box(t, `echo $$ >"$BOX"; exec sleep 60`)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	left := make(chan error, 1)
	go func() {
		_, err := RunOnce(ctx, 2*time.Minute, "alpine")
		left <- err
	}()
	waitFor(t, "no client", func() bool { return exists(made) })
	cancel()
	began := time.Now()
	err := <-left
	b, _ := os.ReadFile(made)
	pid, noPID := strconv.Atoi(strings.TrimSpace(string(b)))
	if err == nil || noPID != nil || time.Since(began) > 30*time.Second {
		t.Fatalf("err %v after %s, pid %q", err, time.Since(began), b)
	}
	if p, _ := os.FindProcess(pid); p != nil && p.Signal(syscall.Signal(0)) == nil {
		t.Errorf("the client %d still runs", pid)
	}
	began = time.Now()
	if _, err := RunOnce(context.Background(), 100*time.Millisecond, "alpine"); err == nil || time.Since(began) > 30*time.Second {
		t.Errorf("err %v after the limit, %s", err, time.Since(began))
	}

	os.Remove(made)
	if _, err := RunOnce(ctx, time.Minute, "alpine"); !errors.Is(err, context.Canceled) || exists(made) {
		t.Errorf("err %v, began %v", err, exists(made))
	}
	if _, err := Measure(ctx); err == nil || err.Error() != "docker run df: context canceled" {
		t.Errorf("err = %v", err)
	}
}

// A program that the client began can have the pipe for longer. The answer is there all the same.
func TestRunOnceLeavesThePipe(t *testing.T) {
	defer func(d time.Duration) { grace = d }(grace)
	grace = 500 * time.Millisecond
	for script, want := range map[string]string{"sleep 8 & echo answer": "answer\n <nil>", "sleep 8 & echo no >&2; exit 125": "no\n exit status 125"} {
		box(t, script)
		began := time.Now()
		out, err := RunOnce(context.Background(), time.Minute, "alpine")
		if got := fmt.Sprintf("%s %v", out, err); got != want || time.Since(began) > 7*time.Second {
			t.Errorf("%s: %q after %s", script, got, time.Since(began))
		}
	}
}

// Docker makes no container on a full disk, and says so on its other stream.
func TestMeasureOfAFullDisk(t *testing.T) {
	box(t, `echo "docker: Error response from daemon: no space left on device" >&2; exit 125`)
	if u, err := Measure(context.Background()); err != nil || u.Percent != 100 {
		t.Errorf("%+v %v", u, err)
	}
	box(t, `echo "docker: it does not answer" >&2; exit 125`)
	if u, err := Measure(context.Background()); err == nil || err.Error() != "docker run df: docker: it does not answer" {
		t.Errorf("%+v %v", u, err)
	}
	box(t, `exit 125`)
	if u, err := Measure(context.Background()); err == nil || err.Error() != "docker run df: exit status 125" {
		t.Errorf("%+v %v", u, err)
	}
}

// Ctrl-C in a terminal goes to the whole process group of stackfork.
func TestRunOnceHasItsOwnGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no process groups to send a signal to")
	}
	box(t, `kill -0 -$$ && echo it leads one`)
	if out, err := RunOnce(context.Background(), time.Minute, "alpine"); err != nil || string(out) != "it leads one\n" {
		t.Errorf("%q %v", out, err)
	}
}
