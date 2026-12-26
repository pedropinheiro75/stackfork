package cli

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/state"
)

// Exercise the real detached CLI with a fake Docker executable. This never
// needs a VM, a shared proxy port or the developer's state.
func TestHostProxyProcess(t *testing.T) {
	log := installFakeDocker(t)
	bin := stackforkBinary(t)
	base, legacy := t.TempDir(), t.TempDir()
	args := []string{"--state-dir", base, "--legacy-state-dir", legacy, "proxy"}
	run := func(rest ...string) string {
		t.Helper()
		out, err := exec.Command(bin, append(args, rest...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("proxy %v: %v %s", rest, err, out)
		}
		return string(out)
	}
	t.Cleanup(func() { exec.Command(bin, append(args, "down")...).Run() })
	occupied := httptest.NewServer(http.NotFoundHandler())
	defer occupied.Close()
	_, busy, _ := strings.Cut(occupied.Listener.Addr().String(), ":")
	if err := exec.Command(bin, append(args, "up", "--host", "--port", busy)...).Run(); err == nil {
		t.Fatal("accepted occupied port on first selection")
	}
	if _, err := os.Stat(filepath.Join(base, "proxy", "host.json")); !os.IsNotExist(err) {
		t.Fatal("failed bind selected host backend")
	}
	port := strconv.Itoa(freeTCPPort(t))
	run("up", "--host", "--port", port)
	if !strings.Contains(run("status"), "stackfork-host") {
		t.Fatal("wrong backend")
	}
	dir := filepath.Join(base, "dashboard")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "stackfork.localhost:"+port {
			t.Errorf("dashboard host %s", r.Host)
		}
		fmt.Fprint(w, "dashboard")
	}))
	defer backend.Close()
	check := func(want int) {
		t.Helper()
		req, _ := http.NewRequest("GET", "http://127.0.0.1:"+port+"/", nil)
		req.Host = "stackfork.localhost:" + port
		client := http.Client{Timeout: 3 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want || want == 200 && string(b) != "dashboard" {
			t.Fatalf("status %d, body %q", resp.StatusCode, b)
		}
	}
	check(404)
	lock, err := state.TryLock(filepath.Join(dir, "route.lock"))
	if err != nil {
		t.Fatal(err)
	}
	_, upPort, _ := strings.Cut(backend.Listener.Addr().String(), ":")
	if err := os.WriteFile(filepath.Join(dir, "route-port"), []byte(upPort), 0600); err != nil {
		t.Fatal(err)
	}
	run("reload")
	check(200)
	if err := exec.Command(bin, append(args, "up", "--caddy")...).Run(); err == nil {
		t.Fatal("switched a running proxy")
	}
	check(200)
	lock.Release()
	run("reload")
	check(404)
	run("down")
	run("up")
	check(404)
	run("down")
	if err := exec.Command(bin, append(args, "up", "--host", "--port", upPort)...).Run(); err == nil {
		t.Fatal("took occupied port")
	}
	if data, err := os.ReadFile(log); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if line != "" && !strings.Contains(line, "context inspect") {
				t.Fatalf("contacted daemon: %q", line)
			}
		}
	}
}

// Keep the old listener reachable so a successful dial cannot stand in for
// a live gateway registration. Exercise both the initial and reloaded table.
func TestHostGatewayWithdrawal(t *testing.T) {
	base, legacy := t.TempDir(), t.TempDir()
	t.Setenv("DOCKER_CONTEXT", "")
	t.Setenv("DOCKER_HOST", "unix://"+filepath.Join(base, "unused.sock"))
	bin := stackforkBinary(t)
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	dir, err := state.Dir(base, "sf-site")
	check(err)
	check(state.WritePrivate(filepath.Join(dir, "manifest.json"), state.Manifest{Project: "sf-site", WantRunning: true}))
	check((state.Idle{Minutes: 1, Containers: []string{"abc"}}).Save(dir))
	saved, err := os.ReadFile(filepath.Join(dir, "idle.json"))
	check(err)

	lock := func(path string) *state.Lock {
		t.Helper()
		l, err := state.TryLock(filepath.Join(base, path))
		check(err)
		return l
	}
	watch := lock("watch.lock")
	defer func() { watch.Release() }()
	ready := lock("idle-gateway.lock")
	defer func() { ready.Release() }()
	var writes atomic.Int32
	listen := func(name string) int {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host == "site.localhost" {
				writes.Add(1)
				if r.Header.Get("X-Stackfork-Project") != "sf-site" {
					t.Error("missing idle project")
				}
			}
			fmt.Fprint(w, name)
		}))
		t.Cleanup(s.Close)
		return s.Listener.Addr().(*net.TCPAddr).Port
	}
	old, next := listen("first"), listen("second")
	path := filepath.Join(base, "idle-port")
	check(state.WritePrivate(path, old))
	dash, err := state.Dir(base, "dashboard")
	check(err)
	direct := lock("dashboard/route.lock")
	defer direct.Release()
	check(state.WritePrivate(filepath.Join(dash, "route-port"), old))
	port := strconv.Itoa(freeTCPPort(t))
	run := func(args ...string) {
		t.Helper()
		out, err := exec.Command(bin, append([]string{"--state-dir", base, "--legacy-state-dir", legacy, "proxy"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("proxy %v: %v %s", args, err, out)
		}
	}
	run("up", "--host", "--port", port)
	defer run("down")
	client := &http.Client{Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	visit := func(host string, status int, body string) {
		t.Helper()
		req, err := http.NewRequest("POST", "http://127.0.0.1:"+port+"/", strings.NewReader("write"))
		check(err)
		req.Host = host
		resp, err := client.Do(req)
		check(err)
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		check(err)
		if resp.StatusCode != status || string(b) != body {
			t.Errorf("%s: want %d %q, got %d %q", host, status, body, resp.StatusCode, b)
		}
		if status == 503 && resp.Header.Get("Retry-After") != "5" {
			t.Errorf("Retry-After = %q", resp.Header.Get("Retry-After"))
		}
	}
	const unavailable = "Wake unavailable. Check the Stackfork dashboard and try again.\n"
	visit("site.localhost", 200, "first")
	check(watch.Release())
	visit("site.localhost", 503, unavailable)
	watch = lock("watch.lock")
	check(ready.Release())
	visit("site.localhost", 503, unavailable)
	visit("stackfork.localhost", 200, "first")
	check(state.WritePrivate(path, next))
	ready = lock("idle-gateway.lock")
	visit("site.localhost", 503, unavailable)
	run("reload")
	visit("site.localhost", 200, "second")
	check(os.Remove(path))
	visit("site.localhost", 503, unavailable)
	if got := writes.Load(); got != 2 {
		t.Errorf("forwarded %d writes, want 2", got)
	}
	after, err := os.ReadFile(filepath.Join(dir, "idle.json"))
	check(err)
	if string(saved) != string(after) {
		t.Error("proxy changed the sleep reservation")
	}
}
