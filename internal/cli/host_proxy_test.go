package cli

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
