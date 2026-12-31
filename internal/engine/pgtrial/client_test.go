//go:build linux || darwin

package pgtrial

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestBlockedClient(t *testing.T) {
	for _, trigger := range []string{"cancel", "server exit"} {
		t.Run(trigger, func(t *testing.T) {
			dir := t.TempDir()
			p := inert(t, dir, "blocked")
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			launch := p.launch
			starting := make(chan struct{})
			var writer *exec.Cmd
			var writes int
			p.launch = func(ctx context.Context, path string, args ...string) *exec.Cmd {
				cmd := launch(ctx, path, args...)
				if strings.HasPrefix(args[len(args)-1], "probe=") {
					writes++
					if writer == nil {
						writer = cmd
						close(starting)
					}
				}
				return cmd
			}
			var value [32]byte
			var err error
			finished := make(chan struct{})
			go func() {
				defer close(finished)
				value, err = Create(ctx, p)
			}()
			defer func() {
				cancel()
				<-finished
			}()
			select {
			case <-starting:
			case <-finished:
				t.Fatal("no writer", err)
			}
			// Wait until the writer has consumed the request.
			for {
				if _, statErr := os.Stat(dir + "/blocked"); statErr == nil {
					break
				}
				select {
				case <-finished:
					t.Fatal("writer did not block", err)
				case <-time.After(10 * time.Millisecond):
				}
			}
			if trigger == "cancel" {
				cancel()
			} else if err := p.server.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-finished:
			case <-time.After(4 * time.Second):
				t.Fatal("writer still blocked after", trigger)
			}
			if err == nil || value != [32]byte{} || writes != 1 || p.running() ||
				writer.ProcessState == nil || writer.ProcessState.ExitCode() != -1 {
				t.Fatal("unconfirmed interruption", err, writes, writer.ProcessState)
			}
			if trigger == "cancel" {
				if !errors.Is(err, context.Canceled) || p.stopErr != nil {
					t.Fatal("cancel did not stop cleanly", err, p.stopErr)
				}
			} else if ctx.Err() != nil || p.stopErr == nil {
				t.Fatal("server loss did not stop writer independently", ctx.Err(), p.stopErr)
			}
		})
	}
}

func TestRejectTruncatedClientOutput(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	p := inert(t, dir, "client overflow")
	if err := p.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop, release := context.WithTimeout(context.Background(), 3*time.Second)
		defer release()
		if err := p.Stop(stop); err != nil {
			t.Error(err)
		}
	}()
	for {
		if _, err := os.Stat(dir + "/ready"); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	got, err := p.PSQL(ctx, []string{"-f", "-"}, readRow)
	if err == nil || got.Stdout != nil || got.Stderr != nil || got.ExitCode != 0 || ctx.Err() != nil {
		t.Fatal("accepted incomplete output", err, len(got.Stdout))
	}
}
