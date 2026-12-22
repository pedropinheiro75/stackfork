//go:build enginevm && enginecli

package apple

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// An exited job has no Docker row. Its supervisor can still answer while
// the exact sleep or stop record is current, without polling the guest.
type dormantView struct {
	store  *recovery.Store
	record recovery.Record
	empty  http.Handler
	lists  atomic.Uint32
}

func (d *dormantView) current() bool {
	if d.record.Phase != recovery.Sleeping && d.record.Phase != recovery.Stopped {
		return false
	}
	saved, err := d.store.Load(d.record.Key)
	return err == nil && saved == d.record
}

func (d *dormantView) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !d.current() {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "supervisor unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == containers+"json" {
		d.lists.Add(1)
	}
	d.empty.ServeHTTP(w, r)
}

// Only this test writes the disposable checkout. Project its confirmed
// sleep into the CLI's existing display format during the observation.
// This display-only record has no wake permission, even with a watcher.
func projectSleep(t *testing.T, base string, v *launchInventory) func() {
	t.Helper()
	dir := filepath.Join(base, v.plan.Project)
	path := filepath.Join(dir, "idle.json")
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unexpected idle state", err)
	}
	m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil || m == nil || m.Project != v.plan.Project || m.WantRunning || m.Stopped || m.ConfigSHA256 == "" {
		t.Fatal("unexpected prepared checkout", err)
	}
	p := state.Idle{Containers: []string{v.id}, Services: map[string]string{v.plan.Services[0].Name: v.id}, Snapshot: m.ConfigSHA256}
	if err := p.Save(dir); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
	}
}

func (gateway *gatewayView) checkDormant(t *testing.T, base string, g *readiness, store *recovery.Store, phase recovery.Phase, wakeURL string, deferred bool, run func(...string) (string, error)) string {
	t.Helper()
	v := g.inventory
	before := v.observations.Load()
	sleeping := phase == recovery.Sleeping
	want := g.launch.expected
	want.Phase = phase
	if want.Project != g.route.Project || want.Volume != 1 || g.route.Slot != 1 || want.Generation != g.route.Generation {
		t.Fatal("wrong retired route")
	}
	empty, err := dockerapi.ProjectView(v.plan.Project, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := &dormantView{store: store, record: want, empty: empty}
	if !d.current() {
		t.Fatal("unconfirmed exit record")
	}
	if sleeping && !deferred {
		clear := projectSleep(t, base, v)
		defer clear()
	}
	gateway.dormant.Store(d)
	defer gateway.dormant.Store(nil)
	supervisor := launchInventory{plan: v.plan, id: v.id, view: d}
	supervisor.read(t, t.Context(), v.id+"/json", http.StatusNotFound)
	out, err := run("list", "--json")
	var inv inventory.Inventory
	if err != nil || json.Unmarshal([]byte(out), &inv) != nil || len(inv.Instances) != 1 {
		t.Fatal("missing inventory after VM exit", err)
	}
	if !inv.Proxy.Running || inv.Docker.Reachable == deferred || inv.Docker.Deferred != deferred || inv.Docker.Error != "" {
		t.Fatal("supervisor unreachable after VM exit")
	}
	item := inv.Instances[0]
	if item.Project != v.plan.Project || item.State != inventory.StateStopped ||
		item.Sleeping != sleeping || item.IdlePending || item.WakeURL != wakeURL {
		t.Fatal("wrong checkout state after VM exit", phase)
	}
	if len(item.Services) != 1 || item.Services[0].Name != v.plan.Services[0].Name || item.Services[0].State != inventory.StateStopped {
		t.Fatal("wrong API state after VM exit", phase)
	}
	label := "stopped"
	if sleeping {
		label = "sleeping"
	}
	out, err = run("list")
	lines := strings.Split(out, "\n")
	if err != nil || len(lines) != 2 || !strings.HasPrefix(strings.Join(strings.Fields(lines[1]), " "), v.plan.Project+" "+label+" ") {
		t.Fatal("wrong CLI state after VM exit", label, err)
	}
	out, err = run("open", "--print")
	if wakeURL != "" {
		if !sleeping || err != nil || out != wakeURL {
			t.Fatal("wrong CLI wake URL", err)
		}
	} else if err == nil || strings.Contains(out, "http://") || !strings.Contains(out, "not running") {
		t.Fatal("unexpected URL after exit", err)
	}
	reads := uint32(3)
	if deferred {
		reads = 0
	}
	if !d.current() || d.lists.Load() != reads {
		t.Fatal("unexpected supervisor reads or changed intent", d.lists.Load())
	}
	v.checkRetired(t, t.Context())
	if v.observations.Load() != before {
		t.Fatal("guest queried after exit")
	}
	if wakeURL != "" {
		return out
	}
	t.Log("supervisor reported", label, "after VM exit")
	return ""
}

func TestDormantView(t *testing.T) {
	dir, sleep, peer := newJournal(t, [32]byte{1})
	store := reopen(t, dir, sleep, peer)
	plan := plannedAPI(t)
	empty, err := dockerapi.ProjectView(plan.Project, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 64)
	check := func(record recovery.Record, status int) {
		t.Helper()
		d := &dormantView{store: store, record: record, empty: empty}
		view := launchInventory{plan: plan, id: id, view: d}
		got := view.read(t, t.Context(), "json?all=1", status)
		if status == http.StatusOK {
			if strings.TrimSpace(string(got)) != "[]" {
				t.Fatal("unexpected dormant container")
			}
			status = http.StatusNotFound
		}
		view.read(t, t.Context(), id+"/json", status)
	}
	check(sleep, http.StatusOK)
	wrong := sleep
	wrong.Project = peer.Project
	check(wrong, http.StatusServiceUnavailable)
	wrong = sleep
	wrong.Volume = peer.Volume
	check(wrong, http.StatusServiceUnavailable)
	stop, err := store.Update(sleep, recovery.Stopped)
	if err != nil {
		t.Fatal(err)
	}
	check(sleep, http.StatusServiceUnavailable)
	check(stop, http.StatusOK)
	start, err := store.Update(stop, recovery.Starting)
	if err != nil {
		t.Fatal(err)
	}
	check(start, http.StatusServiceUnavailable)
	ready, err := store.Update(start, recovery.Ready)
	if err != nil {
		t.Fatal(err)
	}
	check(ready, http.StatusServiceUnavailable)
	next, err := store.Update(ready, recovery.Sleeping)
	if err != nil {
		t.Fatal(err)
	}
	check(sleep, http.StatusServiceUnavailable)
	check(next, http.StatusOK)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	check(next, http.StatusServiceUnavailable)
}
