package dockerdisk

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/state"
)

// grace is how long a client of Docker can take to end by itself, and then what still has its
// pipe. It needs a third of a second, and a dashboard that closes waits 5 seconds at most.
var grace = 3 * time.Second

// RunOnce runs one command in a container that Docker removes when it ends, and gives what it
// wrote. args begin after `docker run --rm`.
//
// The client of Docker makes the container and then starts it. One that is stopped between the
// two leaves the container there for good, and a signal does no better than a kill. So when ctx
// or the limit ends, the client has grace to end by itself, and RunOnce waits for that. When
// stackfork itself is stopped, by Ctrl-C or a kill, the client goes on: it is in a session of
// its own, and it holds the other end of its pipe too, because a line to a pipe that nobody
// reads would stop it (SIGPIPE).
//
// ponytail: nobody looks after a client that is alone. One that hangs with Docker stays until
// Docker answers or ends. One that writes more than a pipe holds, some KB, waits there, but the
// commands here write a few lines. Upgrade path: a process that reads the pipe and has the limit.
func RunOnce(ctx context.Context, limit time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	cmd := exec.CommandContext(ctx, "docker", append([]string{"run", "--rm"}, args...)...)
	cmd.Cancel, cmd.WaitDelay = nil, grace
	cmd.SysProcAttr = state.DetachAttr()
	cmd.Stdout, cmd.Stderr = w, w
	if runtime.GOOS != "windows" { // no SIGPIPE there, and a program that gets r can hang on our read
		cmd.Stdin = r // without -i it reads nothing
	}
	err = cmd.Start()
	w.Close()
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	var mu sync.Mutex
	end := make(chan struct{})
	go func() {
		defer close(end)
		for b := make([]byte, 4096); ; {
			n, err := r.Read(b)
			mu.Lock()
			out.Write(b[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	err = cmd.Wait()
	select {
	case <-end:
	case <-time.After(grace): // something that the client began has the pipe still
	}
	mu.Lock()
	defer mu.Unlock()
	return bytes.Clone(out.Bytes()), err
}
