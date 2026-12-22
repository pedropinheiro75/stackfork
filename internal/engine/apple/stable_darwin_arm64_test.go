//go:build enginevm && enginecli

package apple

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/ports"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

const stableHost = "stable.localhost"

// Keep the test allocation below the desktop app's reserved port.
const stablePortEnd = 25999

func stablePlan(root string, source, snapshot []byte, m *state.Manifest) (composeplan.Plan, error) {
	if checkoutIdentity(root, "main", stableHost, source, snapshot, m) != nil || len(m.Ports) != 1 || len(m.Routes)+len(m.HostProcs)+len(m.HostPorts) != 0 {
		return composeplan.Plan{}, composeplan.ErrIdentity
	}
	port := m.Ports[0]
	if port.Host < ports.DefaultStart || port.Host > stablePortEnd {
		return composeplan.Plan{}, composeplan.ErrIdentity
	}
	plan, err := composeplan.FromStableSnapshot(snapshot, root, "main", fixtureBudget(), port)
	if err != nil {
		return composeplan.Plan{}, err
	}
	if _, err := selectAPI(plan); err != nil {
		return composeplan.Plan{}, err
	}
	return plan, nil
}

// An explicit handoff carries only a synthetic value for the same
// prepared service. Docker and the guest never share a disk.
type valueTransfer struct {
	project string
	port    state.PortAlloc
	value   string
}

func (v valueTransfer) check(project string, port state.PortAlloc) error {
	data, err := hex.DecodeString(v.value)
	if v.project != project || v.port != port || err != nil || len(data) != 16 {
		return composeplan.ErrIdentity
	}
	return nil
}

func checkValueTransfer(t *testing.T) {
	port := state.PortAlloc{Host: 21003, Target: 18080, Service: "api"}
	valid := valueTransfer{project: "sf-test", port: port, value: strings.Repeat("ab", 16)}
	if err := valid.check(valid.project, port); err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string]func(*valueTransfer){
		"project": func(v *valueTransfer) { v.project += "-other" },
		"host":    func(v *valueTransfer) { v.port.Host++ },
		"target":  func(v *valueTransfer) { v.port.Target++ },
		"service": func(v *valueTransfer) { v.port.Service = "web" },
		"short":   func(v *valueTransfer) { v.value = v.value[:30] },
		"long":    func(v *valueTransfer) { v.value += "ab" },
		"invalid": func(v *valueTransfer) { v.value = strings.Repeat("z", 32) },
	} {
		v := valid
		edit(&v)
		if !errors.Is(v.check(valid.project, port), composeplan.ErrIdentity) {
			t.Error("accepted invalid transfer", name)
		}
	}
}

func checkStable(t *testing.T, root, base string, command func(context.Context, ...string) *exec.Cmd, transfer *valueTransfer) error {
	run := func(args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		if err := command(ctx, args...).Run(); err != nil {
			t.Fatal("stable checkout", args[0], err)
		}
	}
	checkValueTransfer(t)
	run("prepare", "--hostname", stableHost, "-f", "compose.yaml")
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, project)
	m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	source := read(filepath.Join(root, "compose.yaml"))
	snapshot := read(filepath.Join(dir, "compose.json"))
	plan, err := stablePlan(root, source, snapshot, m)
	if err != nil {
		t.Fatal("default prepare rejected", err)
	}
	port := m.Ports[0]
	var initial string
	if transfer != nil {
		if err := transfer.check(plan.Project, port); err != nil {
			return err
		}
		initial = transfer.value
	}
	if _, err := stablePlan(root, []byte("changed"), snapshot, m); !errors.Is(err, composeplan.ErrIdentity) {
		t.Fatal("accepted changed source")
	}
	if _, err := stablePlan(root, source, append(bytes.Clone(snapshot), ' '), m); !errors.Is(err, composeplan.ErrIdentity) {
		t.Fatal("accepted stale snapshot")
	}
	if _, err := checkoutPlan(root, "main", stableHost, source, snapshot, m); !errors.Is(err, composeplan.ErrIdentity) {
		t.Fatal("random profile accepted the allocation")
	}
	wrong := port
	wrong.Host = ports.DefaultStart
	if wrong.Host == port.Host {
		wrong.Host++
	}
	for _, allocations := range [][]state.PortAlloc{nil, {port, port}, {wrong}} {
		bad := *m
		bad.Ports = allocations
		if _, err := stablePlan(root, source, snapshot, &bad); err == nil {
			t.Fatal("accepted an inconsistent allocation")
		}
	}
	// This fixture uses a fresh, single-worktree repository. A change
	// to the branch or prepared inputs invalidates the handoff.
	current := func() error {
		got, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
		if err != nil || !reflect.DeepEqual(got, m) {
			return composeplan.ErrIdentity
		}
		for name, want := range map[string][]byte{
			filepath.Join(root, ".git", "HEAD"): []byte("ref: refs/heads/main\n"),
			filepath.Join(root, "compose.yaml"): source,
			filepath.Join(dir, "compose.json"):  snapshot,
		} {
			data, err := os.ReadFile(name)
			if err != nil || !bytes.Equal(data, want) {
				return composeplan.ErrIdentity
			}
		}
		return nil
	}
	service := forward.Service{Project: [32]byte{1}, Slot: 1}
	want := net.JoinHostPort("127.0.0.1", strconv.Itoa(port.Host))
	publish := checkoutProxy(plan, base, command)
	if !t.Run("recovery", func(t *testing.T) {
		var held *forward.Port
		var err error
		if transfer != nil {
			start := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
			held, err = forward.Reclaim(ctx, service, port.Host, current)
			cancel()
			t.Log("exclusive reservation after Docker stop", time.Since(start))
		} else {
			held, err = forward.Reserve(service, port.Host)
		}
		if err != nil {
			t.Fatal(err)
		}
		releasePort(t, held)
		// Keep this exact reservation until the proxy has withdrawn its route.
		if conflict, err := forward.Reserve(service, port.Host); err == nil {
			conflict.Close(t.Context())
			t.Fatal("accepted a second reservation on the service port")
		}
		runProfile(t, probe.Normal, noFault, coldProfile{
			initialValue: initial, reserved: held, plan: plan, hostname: stableHost, other: "topic.localhost", disk: newDisk(t),
			publish: func(t *testing.T, routes []proxy.Route) (string, checkoutChecks) {
				if len(routes) != 1 || routes[0].Target != want {
					t.Fatal("wrong reserved service port")
				}
				return publish(t, routes)
			},
		})
	}) {
		return errors.New("stable checkout recovery failed")
	}

	// The exclusive listener also refuses connections in TIME_WAIT.
	// Check for a live listener and use the allocator's bind probe.
	if ports.Listening(port.Host) || ports.Bound(port.Host) {
		t.Fatal("prepared service port still in use")
	}
	idle, err := state.ReadIdle(dir)
	if err != nil || idle.Minutes != 1 || idle.Reserved() {
		t.Fatal("unexpected policy after manual stop", err)
	}
	run("idle", "off")
	if idle, err := state.ReadIdle(dir); err != nil || idle.Minutes != 0 || idle.Reserved() {
		t.Fatal("idle policy still active", err)
	}
	t.Log("released the prepared service port and verified CLI idle enrollment")
	return nil
}

// The disposable supervisor owns this checkout. Only project an exact
// sleeping journal record after the CLI has accepted the entry and port.
func enrollSleep(t *testing.T, dir string, prior, next *readiness, hostPort int) func(bool) {
	t.Helper()
	want := prior.launch.expected
	want.Phase = recovery.Sleeping
	saved, err := next.launch.store.Load(want.Key)
	if err != nil || saved != want || next.idleProject != prior.inventory.plan.Project || next.idleProject != filepath.Base(dir) {
		t.Fatal("unexpected sleep record", err)
	}
	path := filepath.Join(dir, "manifest.json")
	m, err := state.ReadManifest(path)
	if err != nil || m == nil || m.Project != next.idleProject || m.WantRunning || m.Stopped || m.ConfigSHA256 == "" {
		t.Fatal("unexpected checkout intent", err)
	}
	if port, err := lifecycle.IdlePort(dir, m); err != nil || port != hostPort {
		t.Fatal("wrong idle port", err)
	}
	p, err := state.ReadIdle(dir)
	if err != nil || p.Minutes != 1 || p.Reserved() {
		t.Fatal("missing CLI enrollment", err)
	}
	p.Containers = []string{prior.inventory.id}
	p.Services = map[string]string{prior.inventory.plan.Services[0].Name: prior.inventory.id}
	p.Snapshot = m.ConfigSHA256
	if err := p.Save(dir); err != nil {
		t.Fatal(err)
	}
	state.SetWantRunning(dir, true)

	// Only a successful launch clears the saved reservation. Mirror the
	// manual stop while the watcher and policy are still in place.
	return func(stopped bool) {
		t.Helper()
		record := next.launch.expected
		record.Phase = recovery.Ready
		if stopped {
			record.Phase = recovery.Stopped
		}
		if got, err := next.launch.store.Load(record.Key); err != nil || got != record {
			t.Fatal("wrong launch phase", got, err)
		}
		if stopped {
			state.SetWantRunning(dir, false)
			m, err := state.ReadManifest(path)
			if err != nil || m == nil || m.WantRunning {
				t.Fatal("manual stop lost", err)
			}
			return
		}
		saved, err := state.ReadIdle(dir)
		if err != nil || !saved.Sleeping() || len(saved.Containers) != 1 || saved.Containers[0] != prior.inventory.id || saved.Snapshot != p.Snapshot || saved.Minutes != 1 {
			t.Fatal("CLI observation changed sleep", err)
		}
		if err := saved.Awake(dir); err != nil {
			t.Fatal(err)
		}
	}
}
