//go:build enginevm && enginecli

package apple

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// Compose discovers the reserved gateway even while the VM is off. The
// guest's authenticated status still controls admission behind that port.
func checkoutProxy(plan composeplan.Plan, base string, command func(context.Context, ...string) *exec.Cmd) publishCheckout {
	return func(t *testing.T, routes []proxy.Route) (string, checkoutChecks) {
		t.Helper()
		if len(routes) != 1 {
			t.Fatal("expected one checkout route")
		}
		target, err := netip.ParseAddrPort(routes[0].Target)
		if err != nil || target.Addr().String() != "127.0.0.1" || target.Port() == 0 {
			t.Fatal("invalid checkout gateway")
		}
		service := plan.Services[0]
		row := dockerapi.Container{
			Project: plan.Project, Service: service.Name, ID: digest([]byte(rand.Text())),
			ConfigHash: digest([]byte(rand.Text())), Running: true, Target: service.Target, Published: target.Port(),
		}
		endpoint, gateway := gatewaySocket(t, row)
		execCLI := func(args ...string) (string, error) {
			t.Helper()
			// Cleanup runs after the test context is cancelled.
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := command(ctx, args...)
			cmd.Env = append(cmd.Env, "DOCKER_HOST="+endpoint)
			out, err := cmd.CombinedOutput()
			return strings.TrimSpace(string(out)), err
		}
		run := func(args ...string) {
			t.Helper()
			out, err := execCLI(args...)
			if err != nil {
				t.Fatalf("stackfork %s: %v: %s", args[0], err, out)
			}
		}
		// The API target is outside the list of inferred HTTP ports.
		entry := func(path string) {
			args := []string{"learn", "record", "entry", "--service", service.Name, "--port", strconv.Itoa(int(service.Target))}
			if path != "" {
				args = append(args, "--path", path)
			}
			run(args...)
		}
		entry("")
		t.Cleanup(func() { run("learn", "record", "entry", "--remove") })
		listener, err := proxy.ListenLoopback(0)
		if err != nil {
			t.Fatal(err)
		}
		addr := listener.Addr().(*net.TCPAddr)
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if proxy.UsesHost(base) {
				run("proxy", "down")
			}
			if proxy.HostRunning(base) {
				t.Error("checkout proxy still running")
			}
		})
		run("proxy", "up", "--host", "--port", strconv.Itoa(addr.Port))
		if !proxy.HostRunning(base) {
			t.Fatal("missing CLI host proxy")
		}
		var rounds, exits int
		var active *launchInventory
		var confirmPhase func(bool)
		want := "http://" + net.JoinHostPort(routes[0].Hostname, strconv.Itoa(addr.Port))
		t.Cleanup(func() {
			if !t.Failed() && (rounds != 4 || exits != rounds || active != nil) {
				t.Error("incomplete CLI inventory checks", rounds, exits)
			}
			gateway.withdrawn.Store(true)
			run("proxy", "reload")
			if !gateway.listedEmpty.Load() {
				t.Error("Compose did not retrieve an empty gateway list during reload")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			g := readiness{addr: addr.String(), transport: &http.Transport{DisableKeepAlives: true}}
			if code := g.get(ctx, routes[0].Hostname, "/"); code != http.StatusNotFound {
				t.Fatal("withdrawn CLI route", code)
			}
			t.Log("CLI proxy withdrew the checkout route")
		})
		inventory := func(v *launchInventory, retired bool) {
			if retired {
				if active != v {
					t.Fatal("retired a different CLI inventory view")
				}
				active = nil
				rounds++
			} else {
				if exits != rounds || active != nil || gateway.launch.Load() == v {
					t.Fatal("missing retirement or reused CLI inventory view")
				}
				active = v
				gateway.launch.Store(v)
			}
			if confirmPhase != nil {
				confirmPhase(retired)
			}
			checkCLIInventory(t, v, gateway, retired, want, execCLI)
		}
		// Register the actual loopback port only for the final wake. Keep
		// it registered through manual stop to check that stop wins.
		var printed string
		offerWake := func(prior, g *readiness) string {
			if "http://"+g.hostname != want || exits != 3 || printed != "" || gateway.launch.Load() != prior.inventory || g.primaryPort.Address() != target.String() {
				t.Fatal("unexpected CLI wake")
			}
			port := filepath.Join(base, "idle-port")
			if _, err := os.Lstat(port); !os.IsNotExist(err) {
				t.Fatal("unexpected existing gateway registration", err)
			}
			if err := state.WritePrivate(port, int(target.Port())); err != nil {
				t.Fatal(err)
			}
			path := g.probePath()
			entry(path)
			defer entry("")
			if g.idleProject != "" {
				run("idle", "on", "1")
				confirmPhase = enrollSleep(t, filepath.Join(base, plan.Project), prior, g, int(target.Port()))
				// The stale port file alone grants no wake route.
				run("proxy", "reload")
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				if g.get(ctx, g.hostname, path) != http.StatusNotFound {
					t.Fatal("stale gateway routed a request")
				}
				gateway.checkDormant(t, base, prior, g.launch.store, recovery.Sleeping, "", true, execCLI)
			}
			lock, err := state.TryLock(filepath.Join(base, "watch.lock"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := lock.Release(); err != nil {
					t.Error(err)
				}
			})
			if lifecycle.GatewayPort(base) != 0 {
				t.Fatal("revived stale gateway on election")
			}
			withdraw, err := lifecycle.RegisterGateway(base, int(target.Port()))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := withdraw(); err != nil {
					t.Error(err)
				}
			})
			if g.idleProject == "" {
				// A watcher for another checkout cannot enable a random-port reservation.
				gateway.checkDormant(t, base, prior, g.launch.store, recovery.Sleeping, "", false, execCLI)
				if g.visits.Load() != 0 {
					t.Fatal("unexpected traffic from inventory")
				}
				return ""
			}
			run("proxy", "reload")
			url := gateway.checkDormant(t, base, prior, g.launch.store, recovery.Sleeping, want+path, true, execCLI)
			// The CLI must print the exact prepared authority and path.
			// Dial the proxy's loopback address without resolving the name.
			printed = strings.TrimPrefix(url, want)
			if printed != path || g.visits.Load() != 0 {
				t.Fatal("unexpected traffic before URL wake")
			}
			t.Log("CLI offered a wake URL without starting the guest")
			return printed
		}
		afterExit := func(g *readiness, phase recovery.Phase) {
			if active != nil || exits+1 != rounds || g.inventory != gateway.launch.Load() {
				t.Fatal("unexpected checkout exit")
			}
			gateway.checkDormant(t, base, g, g.launch.store, phase, "", false, execCLI)
			if phase == recovery.Stopped {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				if lifecycle.GatewayPort(base) != int(target.Port()) {
					t.Fatal("gateway registration lost before manual stop check")
				}
				path := printed
				if confirmPhase == nil {
					path = g.probePath()
				}
				if path == "" || g.get(ctx, g.hostname, path) != http.StatusBadGateway {
					t.Fatal("retired port accepted a request")
				}
				if confirmPhase != nil {
					// Require a successful empty listing. A failed lookup
					// also removes the route and would mask a regression.
					gateway.withdrawn.Store(true)
					run("proxy", "reload")
					after, stop := context.WithTimeout(t.Context(), 3*time.Second)
					defer stop()
					if !gateway.listedEmpty.Swap(false) || g.get(after, g.hostname, path) != http.StatusNotFound {
						t.Fatal("manual stop left a wake route")
					}
				}
			}
			exits++
		}
		return addr.String(), checkoutChecks{inventory: inventory, afterExit: afterExit, offerWake: offerWake}
	}
}

// Keep the route reserved across boots. Once a guest is ready, only its
// authenticated launch view may answer the two CLI inventory commands.
type gatewayView struct {
	launch                 atomic.Pointer[launchInventory]
	dormant                atomic.Pointer[dormantView]
	withdrawn, listedEmpty atomic.Bool
	refusals               atomic.Uint32
}

func gatewaySocket(t *testing.T, row dockerapi.Container) (string, *gatewayView) {
	t.Helper()
	live, err := dockerapi.ProjectView(row.Project, []dockerapi.Container{row})
	if err != nil {
		t.Fatal(err)
	}
	empty, err := dockerapi.ProjectView(row.Project, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the path within the macOS Unix socket limit.
	dir, err := os.MkdirTemp("/tmp", "sf-route-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(dir, "gateway.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var gateway gatewayView
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := empty
		withdrawn := gateway.withdrawn.Load()
		if d := gateway.dormant.Load(); !withdrawn && d != nil {
			h = d
		} else if !withdrawn {
			v := gateway.launch.Load()
			if v == nil {
				live.ServeHTTP(w, r)
				return
			}
			h = v.view
		}
		// Route generation also drops a service on a Compose error. Require
		// a successful empty listing so an error cannot stand in for removal.
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if withdrawn && strings.HasSuffix(r.URL.Path, "/containers/json") && rec.Code == http.StatusOK && strings.TrimSpace(rec.Body.String()) == "[]" {
			gateway.listedEmpty.Store(true)
		}
		if strings.HasSuffix(r.URL.Path, "/containers/json") && rec.Code == http.StatusServiceUnavailable {
			gateway.refusals.Add(1)
		}
		for key, values := range rec.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(rec.Code)
		w.Write(rec.Body.Bytes())
	})
	server := &http.Server{Handler: handler, ReadHeaderTimeout: time.Second, WriteTimeout: time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != http.ErrServerClosed {
			t.Error(err)
		}
	})
	return "unix://" + path, &gateway
}

func checkCLIInventory(t *testing.T, v *launchInventory, gateway *gatewayView, retired bool, want string, run func(...string) (string, error)) {
	t.Helper()
	observed, refused := v.observations.Load(), gateway.refusals.Load()
	check := func(command string) {
		t.Helper()
		if retired {
			refused++
		} else {
			observed++
		}
		if v.observations.Load() != observed || gateway.refusals.Load() != refused {
			t.Fatal("unexpected guest observations or refusals", command, retired, v.observations.Load(), gateway.refusals.Load())
		}
	}
	out, err := run("list", "--json")
	var inv inventory.Inventory
	if err != nil || json.Unmarshal([]byte(out), &inv) != nil || len(inv.Instances) != 1 {
		t.Fatal("missing CLI inventory", err)
	}
	check("list")
	item := inv.Instances[0]
	if item.Sleeping || item.IdlePending || !inv.Proxy.Running || item.Project != v.plan.Project || len(item.Services) != 1 || item.Services[0].Name != v.plan.Services[0].Name {
		t.Fatal("wrong project or API in CLI inventory")
	}
	if retired {
		// Only the supervisor can confirm a stop after the launch retires.
		if !inv.Docker.Silent() || inv.Docker.Error == "" || item.WakeURL != "" ||
			item.State != inventory.StateUnknown || item.Services[0].State != inventory.StateUnknown {
			t.Fatal("expected unknown state while the API refuses inventory", item.State, item.Services[0].State)
		}
	} else if !inv.Docker.Reachable || item.State != inventory.StateRunning || item.Services[0].State != inventory.StateRunning {
		t.Fatal("missing live API in CLI inventory")
	}
	got, err := run("open", "--print")
	check("open")
	if retired {
		if err == nil || !strings.Contains(got, "instance state is unknown: Docker does not answer") ||
			strings.Contains(got, "://") || strings.Contains(got, "stackfork up") {
			t.Fatal("open did not reject retired service", err, got)
		}
	} else if err != nil || strings.TrimSuffix(got, "/") != want {
		t.Fatalf("open returned %q, want %q: %v", got, want, err)
	}
	t.Log("checked CLI list and open, retired", retired)
}
