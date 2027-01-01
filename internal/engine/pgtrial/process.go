package pgtrial

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

const pgBin = "/usr/lib/postgresql/17/bin"

// The launcher must bind the command to its context with exec.CommandContext.
type processes struct {
	launch               func(context.Context, string, ...string) *exec.Cmd
	server               *exec.Cmd
	done                 chan struct{}
	stopErr              error
	serverErr, clientErr *stream
}

// NewProcesses owns one server attempt. The fixture supplies a launcher
// bound to the provided context and its own isolated executable.
func NewProcesses(launch func(context.Context, string, ...string) *exec.Cmd) *processes {
	return &processes{launch: launch}
}

// Keep draining even when the result is unusable. A failed stop can
// leave the server writing while the fixture reports the failure.
type stream struct {
	mu       sync.Mutex
	data     []byte
	overflow bool
}

func (s *stream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := min(len(p), guest.OutputLimit-len(s.data))
	s.data = append(s.data, p[:n]...)
	if n < len(p) {
		s.overflow = true
	}
	return len(p), nil
}

func (s *stream) tail() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.data[max(0, len(s.data)-512):])
}

// Diagnostic returns one printable line after a failed trial. Only the
// trusted stand-ins may supply stderr. Never include query output.
func (p *processes) Diagnostic(err error) string {
	if err == nil {
		return ""
	}
	cause := err.Error()
	line := []byte(cause[:min(len(cause), 240)] + " server=" + p.serverErr.tail() + " client=" + p.clientErr.tail())
	for i, b := range line {
		if b < ' ' || b > '~' {
			line[i] = ' '
		}
	}
	return string(line)
}

func (p *processes) command(ctx context.Context, name string, args ...string) (*exec.Cmd, *stream, *stream) {
	cmd := p.launch(ctx, pgBin+"/"+name, args...)
	cmd.Env = []string{"LC_ALL=C", "TZ=Etc/UTC", "PATH=" + pgBin + ":/bin"}
	out, diag := &stream{}, &stream{}
	cmd.Stdout, cmd.Stderr = out, diag
	switch name {
	case "postgres":
		p.serverErr = diag
	case "psql":
		p.clientErr = diag
	}
	cmd.WaitDelay = 250 * time.Millisecond
	return cmd, out, diag
}

func (p *processes) Start(ctx context.Context) error {
	if p.server != nil || p.launch == nil || expired(ctx) != nil {
		return errors.New("invalid server attempt")
	}
	// The session gives Stop a separate budget, even on cancellation.
	cmd, out, diag := p.command(context.Background(), "postgres", "-D", "/data/cluster",
		"-c", "listen_addresses=", "-k", "/run/pgtrial", "-p", "5432")
	p.server = cmd
	if err := cmd.Start(); err != nil {
		return err
	}
	p.done = make(chan struct{})
	go func() {
		defer close(p.done)
		p.stopErr = cmd.Wait()
		if out.overflow || diag.overflow {
			p.stopErr = errors.New("server output too large")
		}
	}()
	return nil
}

func (p *processes) running() bool {
	if p.done == nil {
		return false
	}
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

const (
	socketFailure = "psql: error: connection to server on socket \"/run/pgtrial/.s.PGSQL.5432\" failed: "
	missingSocket = socketFailure + "No such file or directory\n" +
		"\tIs the server running locally and accepting connections on that socket?\n"
	startingServer = socketFailure + "FATAL:  the database system is starting up\n"
)

func (p *processes) PSQL(ctx context.Context, args []string, stdin string) (guest.JobResult, error) {
	var empty guest.JobResult
	if !p.running() || expired(ctx) != nil {
		return empty, errors.New("client unavailable")
	}
	// A blocked client may never observe a server exit. Stop it without
	// spending the rest of the session budget or cancelling the caller.
	client, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-p.done:
			cancel()
		case <-client.Done():
		}
	}()
	cmd, out, diag := p.command(client, "psql", args...)
	cmd.Stdin = strings.NewReader(stdin)
	err := cmd.Run()
	if !p.running() || expired(ctx) != nil || out.overflow || diag.overflow {
		return empty, errors.New("incomplete client attempt")
	}
	if err != nil {
		var exit *exec.ExitError
		if stdin == identity && errors.As(err, &exit) && exit.ExitCode() == 2 && len(out.data) == 0 {
			switch string(diag.data) {
			case missingSocket, startingServer:
				return empty, ErrStarting
			}
		}
		return empty, errors.New("client exited unsuccessfully")
	}
	return guest.JobResult{Stdout: out.data, Stderr: diag.data}, nil
}

func (p *processes) Stop(ctx context.Context) error {
	if p.done == nil {
		return nil
	}
	if !p.running() {
		return errors.New("server exited before shutdown")
	}
	err := p.server.Process.Signal(os.Interrupt)
	select {
	case <-p.done:
		return errors.Join(err, p.stopErr, expired(ctx))
	case <-ctx.Done():
		// Wait still owns reaping. The job must contain any descendants.
		return errors.Join(ctx.Err(), p.server.Process.Kill())
	}
}
