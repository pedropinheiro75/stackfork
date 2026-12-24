package lifecycle

import (
	"os"
	"path/filepath"
	"testing"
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
	release, err := HoldCloneSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if err := IdleTransition(t.Context(), dir, IdleWake, time.Time{}); err == nil || err.Error() != "background work is using the sleeping environment" {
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
	p := state.Idle{Minutes: 1, Pending: true, PendingTarget: "exited", Containers: []string{"web"}}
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
