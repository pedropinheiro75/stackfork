//go:build enginevm && enginecli

package apple

import (
	"context"
	"crypto/rand"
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
	"github.com/pedropinheiro75/stackfork/internal/proxy"
)

// Compose discovers the reserved gateway even while the VM is off. The
// guest's authenticated status still controls admission behind that port.
func checkoutProxy(plan composeplan.Plan, base string, command func(context.Context, ...string) *exec.Cmd) func(*testing.T, []proxy.Route) string {
	return func(t *testing.T, routes []proxy.Route) string {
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
		endpoint, withdraw := gatewaySocket(t, row)
		run := func(args ...string) string {
			t.Helper()
			// Cleanup runs after the test context is cancelled.
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := command(ctx, args...)
			cmd.Env = append(cmd.Env, "DOCKER_HOST="+endpoint)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("stackfork %s: %v: %s", args[0], err, out)
			}
			return strings.TrimSpace(string(out))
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
		want := "http://" + net.JoinHostPort(routes[0].Hostname, strconv.Itoa(addr.Port))
		if got := run("open", "--print"); strings.TrimSuffix(got, "/") != want {
			t.Fatalf("open returned %q, want %q", got, want)
		}
		t.Cleanup(func() {
			withdraw()
			run("proxy", "reload")
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			g := readiness{addr: addr.String(), transport: &http.Transport{DisableKeepAlives: true}}
			if code := g.get(ctx, routes[0].Hostname, "/"); code != http.StatusNotFound {
				t.Fatal("withdrawn CLI route", code)
			}
			t.Log("CLI proxy withdrew the checkout route")
		})
		return addr.String()
	}
}

func gatewaySocket(t *testing.T, row dockerapi.Container) (string, func()) {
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
	var withdrawn, listedEmpty atomic.Bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !withdrawn.Load() {
			live.ServeHTTP(w, r)
			return
		}
		// Route generation also drops a service on a Compose error. Require
		// a successful empty listing so an error cannot stand in for removal.
		rec := httptest.NewRecorder()
		empty.ServeHTTP(rec, r)
		if strings.HasSuffix(r.URL.Path, "/containers/json") && rec.Code == 200 && strings.TrimSpace(rec.Body.String()) == "[]" {
			listedEmpty.Store(true)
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
		if withdrawn.Load() && !listedEmpty.Load() {
			t.Error("Compose did not retrieve an empty gateway list")
		}
	})
	return "unix://" + path, func() { withdrawn.Store(true) }
}
