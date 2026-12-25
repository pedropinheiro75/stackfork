package lifecycle

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

func TestIdleOptInAndProtection(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	p, err := state.ReadIdle(dir)
	if err != nil || p.Eligible(now) {
		t.Fatal("existing stack opted in")
	}
	if err := ConfigureIdle(dir, "active", 0); err == nil {
		t.Fatal("accepted zero minutes")
	}
	if err := (state.Idle{Minutes: 30}).Save(dir); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"pin", "unpin", "active"} {
		if err := ConfigureIdle(dir, op, 30); err != nil {
			t.Fatal(err)
		}
		p, err = state.ReadIdle(dir)
		if err != nil || p.Eligible(now) != (op == "unpin") {
			t.Errorf("policy %s: %+v", op, p)
		}
	}
	if !p.Eligible(now.Add(time.Hour)) {
		t.Fatal("protection never expires")
	}
	if err := ConfigureIdle(dir, "active", 1); err != nil {
		t.Fatal(err)
	}
	q, _ := state.ReadIdle(dir)
	if q.Until < p.Until {
		t.Fatal("shortened another lease")
	}
	if fi, err := os.Stat(filepath.Join(dir, "idle.json")); err != nil || fi.Mode().Perm()&0077 != 0 && os.PathSeparator == '/' {
		t.Error("policy not private")
	}
}

func TestIdleLocksAndWork(t *testing.T) {
	dir := t.TempDir()
	release, err := HoldWork(dir)
	if err != nil {
		t.Fatal(err)
	}
	release2, err := HoldWork(dir)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if busy, err := IdleWorkActive(dir); err != nil || !busy {
		t.Fatal("missed parallel work")
	}
	release2()
	if busy, err := IdleWorkActive(dir); err != nil || busy {
		t.Fatal("work still held")
	}
	hold, err := runs.Hold(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Release()
	if err := IdleTransition(t.Context(), dir, IdleSleep, time.Time{}); err == nil {
		t.Fatal("ignored running plan")
	}
}

func TestIdleReloadKeepsOnlyLiveListeners(t *testing.T) {
	base, legacy := t.TempDir(), t.TempDir()
	dir, err := state.Dir(base, "dashboard")
	if err != nil {
		t.Fatal(err)
	}
	if err := state.WritePrivate(filepath.Join(dir, "route-port"), 51001); err != nil {
		t.Fatal(err)
	}
	if err := state.WritePrivate(filepath.Join(base, "idle-port"), 51002); err != nil {
		t.Fatal(err)
	}
	dash, err := state.AcquireLock(filepath.Join(dir, "route.lock"))
	if err != nil {
		t.Fatal(err)
	}
	watch, err := state.AcquireLock(filepath.Join(base, "watch.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if GatewayPort(base) != 0 {
		t.Fatal("watch election revived an abandoned gateway")
	}
	ready, err := state.AcquireLock(filepath.Join(base, "idle-gateway.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ready.Release()
	routes, err := proxyRoutes(base, legacy, "host")
	if err != nil || len(routes) != 1 || routes[0].Target != "127.0.0.1:51001" || GatewayPort(base) != 51002 {
		t.Fatalf("listeners missing %v %v", routes, err)
	}
	dash.Release()
	watch.Release()
	if routes, err := proxyRoutes(base, legacy, "host"); err != nil || len(routes) != 0 || GatewayPort(base) != 0 {
		t.Fatalf("stale listeners %v", routes)
	}
}

func TestIdleCloneSourceBlocksWake(t *testing.T) {
	dir := t.TempDir()
	if err := (state.Idle{Minutes: 30, Containers: []string{"web"}}).Save(dir); err != nil {
		t.Fatal(err)
	}
	release, err := HoldVolumeCopy(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := IdleTransition(t.Context(), dir, IdleWake, time.Time{}); !errors.Is(err, state.ErrLocked) {
		t.Fatalf("wake guard: %v", err)
	}
}

func TestGatewayRegistrationLifetime(t *testing.T) {
	base := t.TempDir()
	watch, err := state.AcquireLock(filepath.Join(base, "watch.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Release()
	old, err := RegisterGateway(base, 51111)
	if err != nil {
		t.Fatal(err)
	}
	defer old()
	if _, err := RegisterGateway(base, 51112); err != state.ErrLocked || GatewayPort(base) != 51111 {
		t.Fatal("replaced live gateway", err)
	}
	if err := old(); err != nil {
		t.Fatal(err)
	}
	current, err := RegisterGateway(base, 51113)
	if err != nil {
		t.Fatal(err)
	}
	defer current()
	if err := old(); err != nil || GatewayPort(base) != 51113 {
		t.Fatal("late withdrawal removed a new gateway", err)
	}
}

func TestIdleSettleWindow(t *testing.T) {
	dir := t.TempDir()
	p := state.Idle{Minutes: 1, Pending: true, PendingTarget: "exited", Containers: []string{"web"}, Services: map[string]string{"web": "web"}}
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(`{"services":{"web":{}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.Save(dir); err != nil {
		t.Fatal(err)
	}
	for _, age := range []time.Duration{time.Minute, 80 * time.Second} {
		then := time.Now().Add(-age)
		if err := os.Chtimes(filepath.Join(dir, "idle.json"), then, then); err != nil {
			t.Fatal(err)
		}
		if !idleSettled(dir, p, "exited") || idleSettled(dir, p, "running") != (age > 75*time.Second) {
			t.Fatal("wrong grace period for opposite result", age)
		}
	}
}

func TestIdleStopGrace(t *testing.T) {
	dir := t.TempDir()
	p := state.Idle{Minutes: 1, Pending: true, PendingTarget: "exited",
		Containers: []string{"a", "b"}, Services: map[string]string{"web": "a", "db": "b"}}
	if err := p.Save(dir); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		web, db any
		seconds int
		settled bool
	}{
		{"defaults", nil, nil, 80, true},
		{"sequential", "50s", "40s", 82, false},
		{"coordination", "50s", "40s", 97, false},
		{"expired", "50s", "40s", 110, true},
		{"implicit grace", "1m30s", nil, 110, false},
		{"zero", "1m30s", "0s", 110, true},
		{"malformed", "bad", nil, 120, false},
		{"negative", "-5s", nil, 120, false},
		{"overflow", "2000000h", "2000000h", 120, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			services := map[string]map[string]any{"web": {}, "db": {}, "inactive": {"stop_grace_period": "1h"}}
			if tc.web != nil {
				services["web"]["stop_grace_period"] = tc.web
			}
			if tc.db != nil {
				services["db"]["stop_grace_period"] = tc.db
			}
			if err := state.WritePrivate(filepath.Join(dir, "compose.json"), map[string]any{"services": services}); err != nil {
				t.Fatal(err)
			}
			then := time.Now().Add(-time.Duration(tc.seconds) * time.Second)
			if err := os.Chtimes(filepath.Join(dir, "idle.json"), then, then); err != nil {
				t.Fatal(err)
			}
			for _, target := range []string{"exited", ""} {
				p.PendingTarget = target
				if idleSettled(dir, p, "running") != tc.settled || !idleSettled(dir, p, "exited") {
					t.Fatal("wrong stop window", target)
				}
			}
			p.PendingTarget = "running"
			if !idleSettled(dir, p, "exited") || !idleSettled(dir, p, "running") {
				t.Fatal("stop grace delayed a wake")
			}
		})
	}
}

func TestIdleStopWindow(t *testing.T) {
	dir := t.TempDir()
	const model = `{"services":{"web":{"stop_grace_period":"1m35s"},"db":{},"bad":{"stop_grace_period":42},"debug":{"stop_grace_period":"1h"}}}`
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(model), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		selected map[string]string
		want     time.Duration
	}{
		{map[string]string{"db": "b"}, 75 * time.Second},
		{map[string]string{"web": "a", "db": "b"}, 120 * time.Second},
		{map[string]string{"web": "a", "bad": "c"}, 0},
		{map[string]string{"missing": "d"}, 0},
		{nil, 0},
	} {
		if got := idleStopWindow(dir, tc.selected); got != tc.want {
			t.Fatalf("stop window for %v = %v, want %v", tc.selected, got, tc.want)
		}
	}
}

func TestIdleCloneWork(t *testing.T) {
	dir := t.TempDir()
	work, err := HoldWork(dir)
	if err != nil {
		t.Fatal(err)
	}
	if release, err := HoldVolumeCopy(dir); !errors.Is(err, state.ErrLocked) {
		if release != nil {
			release()
		}
		t.Errorf("copy during work: %v", err)
	}
	work()

	copyDone, err := HoldVolumeCopy(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, try := range []func(string) (func(), error){HoldWork, HoldVolumeCopy} {
		if release, err := try(dir); !errors.Is(err, state.ErrLocked) {
			if release != nil {
				release()
			}
			t.Errorf("expected busy during copy, got %v", err)
		}
	}
	copyDone()

	// A refusal after taking either lock must release it.
	if err := (state.Idle{Minutes: 1, Containers: []string{"db"}, Pending: true}).Save(dir); err != nil {
		t.Fatal(err)
	}
	for _, try := range []func(string) (func(), error){HoldWork, HoldVolumeCopy} {
		if release, err := try(dir); err == nil || errors.Is(err, state.ErrLocked) {
			if release != nil {
				release()
			}
			t.Fatalf("expected pending refusal, got %v", err)
		}
	}
	if err := (state.Idle{}).Save(dir); err != nil {
		t.Fatal(err)
	}
	release, err := HoldVolumeCopy(dir)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestIdleCloneOlderWork(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state[1]")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Older clients register a lease under .idle.lock, then keep only
	// the lease while the command runs.
	path := filepath.Join(dir, ".active-123")
	lease, err := state.AcquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	if release, err := HoldVolumeCopy(dir); !errors.Is(err, state.ErrLocked) {
		if release != nil {
			release()
		}
		t.Errorf("missed earlier work: %v", err)
	}
	lease.Release()

	// A crashed client's unlocked file must not block a later copy.
	release, err := HoldVolumeCopy(dir)
	if err != nil {
		t.Fatal(err)
	}
	if lock, err := state.TryLock(filepath.Join(dir, ".idle.lock")); !errors.Is(err, state.ErrLocked) {
		if lock != nil {
			lock.Release()
		}
		t.Errorf("allowed later registration: %v", err)
	}
	release()
	done, err := HoldWork(dir)
	if err != nil {
		t.Fatal(err)
	}
	done()
}

func TestIdleCloneRegistration(t *testing.T) {
	dir := t.TempDir()
	gate, err := state.AcquireLock(filepath.Join(dir, ".idle.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if release, err := HoldVolumeCopy(dir); !errors.Is(err, state.ErrLocked) {
		if release != nil {
			release()
		}
		t.Errorf("ignored registration in progress: %v", err)
	}
	gate.Release()

	bad := filepath.Join(dir, ".active-invalid")
	if err := os.Mkdir(bad, 0700); err != nil {
		t.Fatal(err)
	}
	if release, err := HoldVolumeCopy(dir); err == nil {
		release()
		t.Error("accepted an uncheckable lease")
	}
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	release, err := HoldVolumeCopy(dir)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestIdlePortReady(t *testing.T) {
	for _, tc := range []struct {
		name   string
		action func(net.Conn, context.CancelFunc)
		ready  bool
	}{
		{"open", func(net.Conn, context.CancelFunc) {}, true},
		{"early close", func(c net.Conn, _ context.CancelFunc) { c.Close() }, false},
		{"data", func(c net.Conn, _ context.CancelFunc) { c.Write([]byte("x")) }, true},
		{"cancel", func(_ net.Conn, cancel context.CancelFunc) { cancel() }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				client, peer := net.Pipe()
				defer peer.Close()
				start := time.Now()
				go func() {
					time.Sleep(10 * time.Millisecond)
					tc.action(peer, cancel)
				}()
				if got := idlePortReady(ctx, client); got != tc.ready {
					t.Errorf("ready = %t, want %t", got, tc.ready)
				}
				want := 10 * time.Millisecond
				if tc.name == "open" {
					want = 100 * time.Millisecond
				}
				if elapsed := time.Since(start); elapsed != want {
					t.Errorf("probe took %s, want %s", elapsed, want)
				}
			})
		})
	}
}
