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
	"github.com/pedropinheiro75/stackfork/internal/proxy"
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
		run("learn", "record", "entry", "--service", service.Name, "--port", strconv.Itoa(int(service.Target)))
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
		want := "http://" + net.JoinHostPort(routes[0].Hostname, strconv.Itoa(addr.Port))
		t.Cleanup(func() {
			if !t.Failed() && (rounds != 4 || exits != rounds || active != nil) {
				t.Error("incomplete live and retired CLI inventory checks", rounds)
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
			checkCLIInventory(t, v, gateway, retired, want, execCLI)
		}
		afterExit := func(g *readiness, phase recovery.Phase) {
			if active != nil || exits+1 != rounds || g.inventory != gateway.launch.Load() {
				t.Fatal("unexpected checkout exit")
			}
			checkDormant(t, base, g, phase, gateway, execCLI)
			exits++
		}
		return addr.String(), checkoutChecks{inventory: inventory, afterExit: afterExit}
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
		if inv.Docker.Reachable || inv.Docker.Error == "" || item.State == inventory.StateRunning || item.Services[0].State == inventory.StateRunning {
			t.Fatal("retired API still available")
		}
	} else if !inv.Docker.Reachable || item.State != inventory.StateRunning || item.Services[0].State != inventory.StateRunning {
		t.Fatal("missing live API in CLI inventory")
	}
	got, err := run("open", "--print")
	check("open")
	if retired {
		if err == nil || strings.Contains(got, "http://") || !strings.Contains(got, "not running") {
			t.Fatal("open did not reject retired service", err, got)
		}
	} else if err != nil || strings.TrimSuffix(got, "/") != want {
		t.Fatalf("open returned %q, want %q: %v", got, want, err)
	}
	t.Log("checked CLI list and open, retired", retired)
}
