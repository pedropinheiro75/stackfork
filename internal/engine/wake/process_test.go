//go:build darwin || linux

package wake

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
)

// The child accepts only a private pipe handshake and a request to exit.
func TestLauncherChild(t *testing.T) {
	if os.Getenv("STACKFORK_TEST_LAUNCHER") == "disconnect" {
		// Exit after receiving the first handshake byte on the real wire.
		in := os.NewFile(3, "guest")
		var b [1]byte
		_, err := io.ReadFull(in, b[:])
		check(t, err)
		return
	}
	if os.Getenv("STACKFORK_TEST_LAUNCHER") != "1" {
		return
	}
	in, out := os.NewFile(3, "in"), os.NewFile(4, "out")
	defer in.Close()
	defer out.Close()
	for {
		if _, err := out.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		var b [1]byte
		if _, err := io.ReadFull(in, b[:]); err != nil {
			t.Fatal(err)
		}
		switch b[0] {
		case 'q':
			return
		case 'p':
		default:
			t.Fatal("bad command")
		}
	}
}

func armed(t *testing.T) (*Gate, *recovery.Store, recovery.Record) {
	t.Helper()
	s := journal(t, t.TempDir())
	g, sleep := project(t, s, 1)
	p, route := demandPort(t, sleep)
	check(t, g.Arm(sleep, p, route, func(context.Context, forward.Route, net.Conn) {}))
	return g, s, start(t, g)
}

func TestLaunchRefusal(t *testing.T) {
	g, s, r := armed(t)
	b := newTestBoot(t, r)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	cmd := exec.Command(filepath.Join(dir, "absent"))
	cmd.Dir = dir
	refuse := func(ctx context.Context, r recovery.Record, want error) {
		t.Helper()
		if p, err := g.Launch(ctx, r, b.boot, cmd); p != nil || !errors.Is(err, want) || (cmd != nil && cmd.Process != nil) {
			t.Fatalf("launch returned %v, %v, want %v", p, err, want)
		}
	}
	refuse(ctx, r, recovery.ErrInvalid) // inherited environment
	cmd.Env = []string{}
	refuse(context.Background(), r, recovery.ErrInvalid)
	cmd.Dir = "."
	refuse(ctx, r, recovery.ErrInvalid)
	cmd.Dir = dir
	cmd.Stdout = os.Stdout
	refuse(ctx, r, recovery.ErrInvalid)
	cmd.Stdout = nil
	cmd.Stdin = os.Stdin
	refuse(ctx, r, recovery.ErrInvalid)
	cmd.Stdin = nil
	cmd.Stderr = os.Stderr
	refuse(ctx, r, recovery.ErrInvalid)
	cmd.Stderr = nil

	missing := cmd
	cmd = nil
	refuse(ctx, r, recovery.ErrInvalid)
	cmd = exec.CommandContext(ctx, missing.Path)
	cmd.Dir, cmd.Env = dir, []string{}
	refuse(ctx, r, recovery.ErrInvalid)
	cmd = exec.Command("./absent")
	cmd.Dir, cmd.Env = dir, []string{}
	refuse(ctx, r, recovery.ErrInvalid)
	cmd = exec.Command(missing.Path)
	cmd.Dir, cmd.Env, cmd.Args = dir, []string{}, nil
	refuse(ctx, r, recovery.ErrInvalid)

	// LookPath can make Path absolute while Args[0] remains a bare name.
	t.Setenv("PATH", dir)
	candidate := filepath.Join(dir, "launcher")
	check(t, os.WriteFile(candidate, nil, 0700))
	cmd = exec.Command("launcher")
	if cmd.Err != nil || cmd.Path != candidate {
		t.Fatal("missing lookup control", cmd.Path, cmd.Err)
	}
	cmd.Dir, cmd.Env = dir, []string{}
	refuse(ctx, r, recovery.ErrInvalid)
	cmd = missing

	wrong := r
	wrong.Generation++
	other := newTestBoot(t, wrong)
	for _, boot := range []*session.Boot{nil, {}, other.boot} {
		if _, err := g.Launch(ctx, r, boot, cmd); err != session.ErrRetired {
			t.Fatal("accepted wrong boot", err)
		}
	}
	bad := r
	bad.Volume++
	refuse(ctx, bad, recovery.ErrStale)
	bad = r
	bad.Generation++
	refuse(ctx, bad, recovery.ErrStale)
	bad = r
	bad.Phase = recovery.Ready
	refuse(ctx, bad, recovery.ErrStale)
	refuse(ctx, r, os.ErrNotExist)
	if err := g.Ready(r); err != context.Canceled {
		t.Fatal("accepted readiness after spawn failure", err)
	}
	refuse(ctx, r, context.Canceled)
	check(t, g.Drain(ctx))
	r.Phase = recovery.Stopped
	if got, err := s.Load(r.Key); err != nil || got != r {
		t.Fatal(got, err)
	}
}

func TestLauncherLifetime(t *testing.T) {
	for _, mode := range []string{"stop pending", "failed stop", "cancel", "exit pending", "exit ready", "sleep", "stop", "stalled shutdown"} {
		t.Run(mode, func(t *testing.T) {
			g, s, r := armed(t)
			b := newTestBoot(t, r)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			exe, err := os.Executable()
			check(t, err)
			cmd := exec.Command(exe, "-test.run=^TestLauncherChild$")
			cmd.Dir = t.TempDir()
			cmd.Env = []string{"STACKFORK_TEST_LAUNCHER=1", "GORACE=atexit_sleep_ms=0"}
			input, send, err := os.Pipe()
			check(t, err)
			defer input.Close()
			defer send.Close()
			read, output, err := os.Pipe()
			check(t, err)
			defer read.Close()
			defer output.Close()
			cmd.ExtraFiles = []*os.File{input, output}
			p, err := g.Launch(ctx, r, b.boot, cmd)
			check(t, err)
			defer func() {
				cancel()
				p.Wait()
			}()
			check(t, input.Close())
			check(t, output.Close())
			reply := func() {
				t.Helper()
				var b [1]byte
				_, err := io.ReadFull(read, b[:])
				check(t, err)
				if b[0] != 1 {
					t.Fatal("wrong child reply")
				}
			}
			write := func(b byte) {
				t.Helper()
				_, err := send.Write([]byte{b})
				check(t, err)
			}
			reply()
			want := r
			var cause error
			switch mode {
			case "stop pending":
				check(t, g.Stop())
				want.Phase = recovery.Stopped
				cause = context.Canceled
			case "failed stop":
				check(t, s.Close())
				if err := g.Stop(); !errors.Is(err, os.ErrClosed) {
					t.Fatal("expected journal failure", err)
				}
				cause = os.ErrClosed
			case "cancel":
				cancel()
				cause = context.Canceled
			case "exit pending":
				write('q')
				cause = ErrUnexpectedExit
			default:
				if err := g.Ready(r); err != recovery.ErrInvalid {
					t.Fatal("bypassed control", err)
				}
				b.serve(t, healthy)
				client, err := p.Connect(b.key, b.service, false)
				check(t, err)
				defer client.Close()
				want.Phase = recovery.Ready
				switch mode {
				case "exit ready":
					cause = ErrUnexpectedExit
				case "sleep", "stalled shutdown":
					check(t, g.Sleep())
					want.Phase = recovery.Sleeping
				case "stop":
					check(t, g.Stop())
					want.Phase = recovery.Stopped
				}
				// The published child must survive retirement long enough
				// for the supervisor to finish the shutdown protocol.
				write('p')
				reply()
				if mode == "stalled shutdown" {
					cancel()
					cause = context.Canceled
				} else {
					write('q')
				}
			}
			err = p.Wait()
			if !errors.Is(err, cause) || p.Wait() != err || cmd.ProcessState == nil {
				t.Fatal("unexpected child result", err, cmd.ProcessState)
			}
			if cmd.ProcessState.Success() != (cause == nil || cause == ErrUnexpectedExit) {
				t.Fatal("wrong termination", cmd.ProcessState)
			}
			check(t, g.Drain(t.Context()))
			if again, err := g.Launch(ctx, r, b.boot, cmd); again != nil || err != recovery.ErrInvalid {
				t.Fatal("reused command", err)
			}
			if mode == "failed stop" {
				if !errors.Is(g.Ready(r), os.ErrClosed) {
					t.Fatal("lost stop failure")
				}
				return
			}
			if err := g.Ready(r); err != context.Canceled {
				t.Fatal("accepted stale child", err)
			}
			if got, err := s.Load(r.Key); err != nil || got != want {
				t.Fatal("changed launch intent", got, err)
			}
			if cause == ErrUnexpectedExit {
				replacement, err := s.Recover(r.Key)
				check(t, err)
				r.Generation++
				if replacement != r {
					t.Fatal("lost recovery", replacement)
				}
			}
		})
	}
}

func TestLauncherExitDuringConnect(t *testing.T) {
	g, s, r := armed(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	check(t, err)
	syscall.CloseOnExec(pair[0])
	syscall.CloseOnExec(pair[1])
	own, peer := os.NewFile(uintptr(pair[0]), "host"), os.NewFile(uintptr(pair[1]), "guest")
	defer peer.Close()
	wire, err := net.FileConn(own)
	own.Close()
	check(t, err)
	var h session.Host
	boot, err := h.Begin(wire, relay.Route{Project: r.Project, Generation: r.Generation, Service: 1})
	check(t, err)
	defer boot.Retire(t.Context())
	exe, err := os.Executable()
	check(t, err)
	cmd := exec.Command(exe, "-test.run=^TestLauncherChild$")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"STACKFORK_TEST_LAUNCHER=disconnect", "GORACE=atexit_sleep_ms=0"}
	cmd.ExtraFiles = []*os.File{peer}
	p, err := g.Launch(ctx, r, boot, cmd)
	check(t, err)
	defer func() { cancel(); p.Wait() }()
	check(t, peer.Close())
	if client, err := p.Connect(control.NewKey(), relay.NewKey(), false); client != nil || err == nil {
		t.Fatal("accepted lost connection")
	}
	if err := p.Wait(); !errors.Is(err, ErrStartupLost) {
		t.Fatal("missed startup loss", err)
	}
	if got, err := s.Load(r.Key); got != r || err != nil {
		t.Fatal("lost intent", got, err)
	}
	check(t, g.Drain(ctx))
	check(t, boot.Retire(ctx))
	next, err := s.Recover(r.Key)
	check(t, err)
	r.Generation++
	if next != r {
		t.Fatal("wrong retry generation", next, r)
	}
	retryWire, other := net.Pipe()
	defer other.Close()
	retry, err := h.Begin(retryWire, relay.Route{Project: next.Project, Generation: next.Generation, Service: 1})
	check(t, err)
	check(t, retry.Retire(ctx))
}
