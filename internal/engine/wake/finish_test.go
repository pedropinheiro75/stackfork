//go:build darwin || linux

package wake

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
)

// The launcher and control peer are independent so the test can withhold
// an exit even after an authenticated shutdown acknowledgement.
func startChild(t *testing.T, g *Gate, r recovery.Record, boot *session.Boot) (*Process, func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	exe, err := os.Executable()
	check(t, err)
	cmd := exec.Command(exe, "-test.run=^TestLauncherChild$")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"STACKFORK_TEST_LAUNCHER=1", "GORACE=atexit_sleep_ms=0"}
	input, send, err := os.Pipe()
	check(t, err)
	defer input.Close()
	t.Cleanup(func() { send.Close() })
	read, output, err := os.Pipe()
	check(t, err)
	defer read.Close()
	defer output.Close()
	cmd.ExtraFiles = []*os.File{input, output}
	p, err := g.Launch(ctx, r, boot, cmd)
	check(t, err)
	t.Cleanup(func() { cancel(); p.Wait() })
	var reply [1]byte
	_, err = io.ReadFull(read, reply[:])
	check(t, err)
	if reply[0] != 1 {
		t.Fatal("missing startup signal")
	}
	return p, func() {
		t.Helper()
		_, err := send.Write([]byte{'q'})
		check(t, err)
	}
}

func TestFinish(t *testing.T) {
	for _, mode := range []string{"sleep", "stop", "disconnect", "silent", "stalled exit"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			g, s, r := armed(t)
			b := newTestBoot(t, r)
			p, quit := startChild(t, g, r, b.boot)
			requested := make(chan struct{})
			samples := 0
			server := b.serve(t, func() control.Status {
				samples++
				if samples == 3 {
					close(requested)
					if mode == "silent" {
						<-ctx.Done()
					}
				}
				return healthy()
			})
			_, err := p.Connect(b.key, b.service, false)
			check(t, err)
			if err := p.Finish(ctx, Graceful); err != recovery.ErrInvalid {
				t.Fatal("retired live launch", err)
			}
			if mode == "stop" {
				check(t, g.Stop())
				r.Phase = recovery.Stopped
			} else {
				check(t, g.Sleep())
				r.Phase = recovery.Sleeping
			}
			if p.Finish(t.Context(), Graceful) != recovery.ErrInvalid || p.Finish(ctx, 0) != recovery.ErrInvalid {
				t.Fatal("unbounded or unknown operation")
			}
			exit := Graceful
			if mode == "disconnect" {
				exit = Disconnect
			}
			stalled := mode == "silent" || mode == "stalled exit"
			grace := ctx
			if stalled {
				var stop context.CancelFunc
				grace, stop = context.WithTimeout(ctx, 300*time.Millisecond)
				defer stop()
			}
			done := make(chan error, 2)
			for range 2 {
				go func() { done <- p.Finish(grace, exit) }()
			}
			if mode != "disconnect" {
				select {
				case <-requested:
				case <-ctx.Done():
					t.Fatal("shutdown not requested")
				}
			}
			if mode != "silent" {
				select {
				case err := <-server:
					if (err == nil) != (mode != "disconnect") {
						t.Fatal("unexpected guest exit", err)
					}
				case <-ctx.Done():
					t.Fatal("guest did not exit")
				}
			}
			if !stalled {
				quit()
			}
			for range 2 {
				if err := <-done; (err != nil) != stalled {
					t.Fatal("finish result", err)
				}
			}
			if err := p.Finish(ctx, exit); (err != nil) != stalled {
				t.Fatal("repeated finish", err)
			}
			// The launch has a separate ten-second deadline. It must
			// already be reaped before this five-second outer wait ends.
			select {
			case <-p.done:
			case <-ctx.Done():
				t.Fatal("launcher survived the shutdown deadline")
			}
			if err := p.Wait(); (err != nil) != stalled || stalled && !errors.Is(err, context.Canceled) {
				t.Fatal("child result", err)
			}
			if exit == Graceful && p.Finish(ctx, Disconnect) != recovery.ErrInvalid {
				t.Fatal("changed exit mode")
			}
			if b.boot.Allows(b.route) {
				t.Fatal("boot survived cleanup")
			}
			if _, err := p.Recover(); err != recovery.ErrInvalid {
				t.Fatal("recovered inactive project", err)
			}
			if saved, err := s.Load(r.Key); saved != r || err != nil {
				t.Fatal("wrong saved phase", saved, err)
			}
			if mode == "sleep" {
				next, err := Open(s, r.Key, time.Second)
				check(t, err)
				route := g.demand.route
				route.Generation++
				check(t, next.Arm(r, g.demand.port, route, func(context.Context, forward.Route, net.Conn) {}))
				check(t, p.Finish(ctx, exit))
				check(t, next.Stop())
				check(t, next.Drain(ctx))
			}
		})
	}
}

func TestFinishHeld(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := journal(t, t.TempDir())
	g, sleep := project(t, s, 1)
	port, route := demandPort(t, sleep)
	entered, draining, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	check(t, g.Arm(sleep, port, route, func(call context.Context, _ forward.Route, _ net.Conn) {
		close(entered)
		<-call.Done()
		close(draining)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}))
	conn, err := net.DialTimeout("tcp", port.Address(), time.Second)
	check(t, err)
	defer conn.Close()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	r := start(t, g)
	b := newTestBoot(t, r)
	p, quit := startChild(t, g, r, b.boot)
	quit()
	if !errors.Is(p.Wait(), ErrUnexpectedExit) {
		t.Fatal("unexpected child success")
	}
	if _, err := p.Recover(); err != recovery.ErrInvalid {
		t.Fatal("recovered before cleanup", err)
	}
	short, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	if err := p.Finish(short, Graceful); err != context.DeadlineExceeded {
		t.Fatal("missed held handler", err)
	}
	select {
	case <-draining:
	case <-ctx.Done():
		t.Fatal("never retired route")
	}
	if _, err := p.Recover(); err != recovery.ErrInvalid {
		t.Fatal("recovered while draining", err)
	}
	close(release)
	if err := p.Finish(ctx, Graceful); !errors.Is(err, ErrUnexpectedExit) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("lost cleanup error", err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := p.Recover(); results <- err }()
	}
	first, second := <-results, <-results
	if first != nil {
		first, second = second, first
	}
	if first != nil || second != recovery.ErrStale {
		t.Fatal("recovery race", first, second)
	}
	r.Generation++
	if saved, err := s.Load(r.Key); saved != r || err != nil {
		t.Fatal("wrong generation", saved, err)
	}
}

func TestFinishRecovery(t *testing.T) {
	for _, mode := range []string{"pending stop", "close failure", "manual stop", "replaced", "ready exit", "failed save"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			g, s, r := armed(t)
			b := newTestBoot(t, r)
			if mode == "close failure" {
				// Use a transport that cannot confirm cleanup.
				boot, err := new(session.Host).Begin(badClose{}, b.route)
				check(t, err)
				b.boot = boot
			}
			p, quit := startChild(t, g, r, b.boot)
			switch mode {
			case "pending stop":
				check(t, g.Stop())
			case "failed save":
				check(t, s.Close())
				if !errors.Is(g.Stop(), os.ErrClosed) {
					t.Fatal("saved after close")
				}
				g.Interrupt() // A later interruption cannot authorize retrying a failed stop.
			default:
				if mode == "ready exit" {
					b.serve(t, healthy)
					_, err := p.Connect(b.key, b.service, false)
					check(t, err)
				}
				quit()
				if err := p.Wait(); !errors.Is(err, ErrUnexpectedExit) || errors.Is(err, ErrStartupLost) != (mode != "ready exit") {
					t.Fatal("wrong loss", err)
				}
			}
			err := p.Finish(ctx, Disconnect)
			if err == nil {
				t.Fatal("reported clean exit")
			}
			switch mode {
			case "pending stop", "failed save":
				if mode == "failed save" && !errors.Is(err, os.ErrClosed) {
					t.Fatal("lost save error", err)
				}
				if _, err := p.Recover(); err != recovery.ErrInvalid {
					t.Fatal("retried stop", err)
				}
			case "close failure":
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatal("lost close error", err)
				}
				if _, err := p.Recover(); !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatal("recovered after failed close", err)
				}
			case "ready exit":
				got, err := p.Recover()
				check(t, err)
				r.Generation++
				if got != r {
					t.Fatal("wrong replacement", got, r)
				}
			default:
				if mode == "manual stop" {
					r, err = s.Update(r, recovery.Stopped)
				} else {
					r, err = s.Recover(r.Key)
				}
				check(t, err)
				if _, err := p.Recover(); err != recovery.ErrStale {
					t.Fatal("stale recovery", err)
				}
				if saved, err := s.Load(r.Key); saved != r || err != nil {
					t.Fatal(saved, err)
				}
			}
		})
	}
}

type badClose struct{}

func (badClose) Close() error { return io.ErrUnexpectedEOF }
