//go:build enginevm

package apple

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

// Only the topic trial loses a running launcher after the restored write.
// Keep its journal open. Reopening with Store.Recover would consume the
// very generation the interrupted process must reserve.
type launcherLoss struct {
	process  *wake.Process
	replaced bool
}

func (g *readiness) loseLauncher(t *testing.T, ctx context.Context, cmd *exec.Cmd, p *wake.Process) {
	t.Helper()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	err := p.Wait()
	var exit *exec.ExitError
	if !errors.Is(err, wake.ErrUnexpectedExit) || errors.Is(err, wake.ErrStartupLost) || !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatal("expected a killed serving launcher", err)
	}
	g.inventory.checkRetired(t, ctx)
	if err := p.Finish(ctx, wake.Disconnect); !errors.Is(err, wake.ErrUnexpectedExit) || ctx.Err() != nil {
		t.Fatal("lost exit during cleanup", err)
	}
	want := g.launch.expected
	want.Phase = recovery.Ready
	if got, err := g.launch.store.Load(want.Key); got != want || err != nil {
		t.Fatal("lost interrupted intent", got, err)
	}
	g.loss.process = p
	t.Logf("lost serving launcher at generation %d after the restored write", want.Generation)
}

func (g *readiness) replaceLauncher(t *testing.T, prior *readiness, peer recovery.Record) {
	t.Helper()
	if g.loss.process == nil || !g.readWake || g.primaryPort != prior.primaryPort || g.host != prior.host {
		t.Fatal("missing original launch owner")
	}
	store := prior.launch.store
	want := prior.launch.expected
	want.Generation++
	g.route.Generation = want.Generation
	gate, got, err := g.loss.process.PrepareReplacement(15*time.Second, func(ctx context.Context, gate *wake.Gate, route forward.Route, c net.Conn) {
		// openSession publishes the fully initialized launch to the handler.
		if g.connection.Load() == nil || g.launch.gate != gate {
			g.visits.Add(1)
			return
		}
		g.serve(ctx, route, c)
	})
	if err != nil || got != want {
		t.Fatal("wrong replacement reservation", got, err)
	}
	if saved, err := store.Load(peer.Key); err != nil || saved != peer {
		t.Fatal("changed peer intent", saved, err)
	}
	g.launch = &launch{store: store, gate: gate, expected: want, completed: make(chan error, g.seriesRequests())}
	t.Cleanup(func() {
		select {
		case <-gate.Done():
		default:
			if err := gate.Stop(); err != nil {
				t.Error(err)
			}
		}
	})
}

func (g *readiness) checkReplacement(t *testing.T) {
	t.Helper()
	want := g.launch.expected
	want.Phase = recovery.Ready
	if saved, err := g.launch.store.Load(want.Key); saved != want || err != nil || g.visits.Load() != 0 || g.admitted.Load() != 0 {
		t.Fatal("expected authenticated replacement before traffic", saved, err, "visits", g.visits.Load(), "admitted", g.admitted.Load())
	}
	g.loss.replaced = true
	t.Logf("generation %d ready before any service request", want.Generation)
}
