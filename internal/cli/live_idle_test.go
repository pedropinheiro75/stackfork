package cli

import (
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dashboard"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

func TestLiveIdleWake(t *testing.T)     { liveIdleWake(t, false) }
func TestLiveHostIdleWake(t *testing.T) { liveIdleWake(t, true) }

func liveIdleWake(t *testing.T, hostProxy bool) {
	liveEnabled(t)
	bin := stackforkBinary(t)
	base, legacy := t.TempDir(), t.TempDir()
	t.Setenv("STACKFORK_PROXY_NAME", "sf-proxy-"+strings.ToLower(rand.Text()))
	before := snapshotDocker(t)
	defer func() { assertSameInventory(t, before, snapshotDocker(t)) }()
	fixture, err := os.ReadFile(filepath.Join(moduleRoot(t), "testdata", "idle", "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var envs []liveInstance
	var dirs, hosts []string
	for _, name := range []string{"first", "second"} {
		root := t.TempDir()
		liveInitRepo(t, root)
		if err := os.WriteFile(filepath.Join(root, "compose.yaml"), fixture, 0600); err != nil {
			t.Fatal(err)
		}
		li := liveInstance{binary: bin, root: root, state: base, legacyState: legacy}
		li.run(t, "prepare", "-f", filepath.Join(root, "compose.yaml"))
		// An engine with no free default pools can still allocate small, unique
		// test networks. Compose owns them and down removes them with the fixture.
		if os.Getenv("STACKFORK_TEST_NETWORKS") == "1" {
			project := li.where(t)["project"].(string)
			network := project + "_default"
			var b [2]byte
			rand.Read(b[:])
			id := strings.TrimSpace(mustRun(t, "docker", "network", "create", "--subnet", fmt.Sprintf("10.%d.%d.0/29", b[0], b[1]), "--label", "com.docker.compose.project="+project, "--label", "com.docker.compose.network=default", network))
			defer exec.Command("docker", "network", "rm", id).Run()
		}
		defer func() {
			if err := exec.Command(bin, li.cli("down", "--volumes")...).Run(); err != nil {
				t.Error(err)
			}
		}()
		li.run(t, "up", "--wait-timeout", "45")
		li.run(t, "exec", "web", "sh", "-c", "echo "+name+" > /data/index.html")
		li.run(t, "idle", "on", "1")
		envs = append(envs, li)
		w := li.where(t)
		dirs = append(dirs, w["state"].(string))
		hosts = append(hosts, w["hostname"].(string))
	}
	envs[1].run(t, "idle", "pin")
	port := freeTCPPort(t)
	defer exec.Command(bin, envs[0].cli("proxy", "down")...).Run()
	args := []string{"proxy", "up", "--port", strconv.Itoa(port)}
	if hostProxy {
		args = append(args, "--host")
	}
	envs[0].run(t, args...)
	watch := func() *dashboard.Server {
		s, err := dashboard.New(base, legacy, "test", 0)
		if err != nil {
			t.Fatal(err)
		}
		s.StartWatch()
		return s
	}
	closeWatch := func(s *dashboard.Server) { s.Close(); s.WaitWatch(nil) }
	srv := watch()
	defer func() {
		if srv != nil {
			closeWatch(srv)
		}
	}()
	get := func(i int, path string) string {
		client := http.Client{Timeout: 90 * time.Second}
		req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/%s", port, path), nil)
		req.Host = fmt.Sprintf("%s:%d", hosts[i], port)
		resp, err := client.Do(req)
		if err != nil {
			return err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return fmt.Sprintf("%d %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	sleeping := func(i int) bool {
		p, err := state.ReadIdle(dirs[i])
		if err != nil {
			t.Fatal(err)
		}
		return p.Sleeping() && !state.Held(filepath.Join(dirs[i], ".lock"))
	}
	wait := func(check func() bool) {
		deadline := time.Now().Add(110 * time.Second)
		for !check() {
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for idle state")
			}
			time.Sleep(time.Second)
		}
	}
	wait(func() bool { return lifecycle.GatewayPort(base) > 0 && get(0, "") == "200 first" })
	release, err := lifecycle.HoldWork(dirs[0])
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	time.Sleep(70 * time.Second)
	if sleeping(0) || sleeping(1) || get(0, "health") != "200 " || get(1, "health") != "200 " {
		t.Fatal("active or pinned environment stopped")
	}
	t.Log("active work and pin protected both projects")
	release()
	release = nil
	wait(func() bool { return sleeping(0) })
	// Both the host proxy and the sleeping gateway can return 503. Only
	// the gateway's response shows that the new route is serving traffic.
	const sleepingReply = "503 Environment unavailable. Check Stackfork and try again."
	if sleeping(1) || get(0, "health") != sleepingReply || !sleeping(0) {
		t.Fatal("health check woke the stack or pin failed")
	}
	envs[1].run(t, "idle", "unpin")
	wait(func() bool { return sleeping(1) })
	checkStopped := func(i int) string {
		t.Helper()
		p, err := state.ReadIdle(dirs[i])
		if err != nil || len(p.Containers) != 1 {
			t.Fatalf("expected one sleeping container: %v", err)
		}
		if got := strings.TrimSpace(mustRun(t, "docker", "inspect", "--format", "{{.State.Status}}", p.Containers[0])); got != "exited" {
			t.Fatalf("sleep left container %s", got)
		}
		return p.Containers[0]
	}
	firstID := checkStopped(0)
	checkStopped(1)
	closeWatch(srv)
	srv = nil
	var child *liveWatcher
	if hostProxy {
		envs[0].run(t, "proxy", "down")
		envs[0].run(t, "proxy", "up")
		child = startLiveWatcher(t, envs[0])
		defer func() { child.close(t) }()
	} else {
		srv = watch()
	}
	wait(func() bool { return lifecycle.GatewayPort(base) > 0 && get(0, "health") == sleepingReply })
	envs[0].run(t, "resume")
	if hostProxy {
		saved := [][]byte{savedSleep(t, dirs[0]), savedSleep(t, dirs[1])}
		child.crash(t, base)
		if got := get(0, "health"); got != "503 Wake unavailable. Check the Stackfork dashboard and try again." {
			t.Fatal("expected host refusal before watcher takeover", got)
		}
		checkSleepingCLI(t, envs, dirs, hosts, port, false)
		checkSavedSleep(t, dirs, saved)
		checkStopped(0)
		checkStopped(1)
		// Pause takeover after election, while idle-port and the host
		// acknowledgement still refer to the dead gateway.
		func() {
			lock, err := state.AcquireLock(filepath.Join(base, "watch.lock"))
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Release()
			checkSleepingCLI(t, envs, dirs, hosts, port, false)
			checkSavedSleep(t, dirs, saved)
		}()
		// No explicit reload or resume after the crash.
		child = startLiveWatcher(t, envs[0])
		wait(func() bool { return lifecycle.GatewayPort(base) > 0 && get(0, "health") == sleepingReply })
		if get(1, "health") != sleepingReply {
			t.Fatal("second sleeping route did not recover")
		}
		checkSleepingCLI(t, envs, dirs, hosts, port, true)
		checkSavedSleep(t, dirs, saved)
		t.Log("watcher restart restored both wake URLs without starting either container")
	}
	if !sleeping(0) || !sleeping(1) {
		t.Fatal("resume started a sleeper")
	}
	checkStopped(0)
	checkStopped(1)
	if got := strings.TrimSpace(envs[0].run(t, "open", "--print")); !strings.HasPrefix(got, "http://"+hosts[0]+":") {
		t.Fatalf("missing wake URL %s", got)
	}
	start := time.Now()
	results := make(chan string, 6)
	for range 6 {
		go func() { results <- get(0, "") }()
	}
	for range 6 {
		if got := <-results; got != "200 first" {
			t.Errorf("wake returned %q", got)
		}
	}
	t.Logf("time to six HTTP responses: %s", time.Since(start))
	if sleeping(0) || !sleeping(1) {
		t.Fatal("wake not isolated")
	}
	checkStopped(1)
	if hostProxy {
		status := func() string {
			return strings.TrimSpace(mustRun(t, "docker", "inspect", "--format", "{{.State.Status}}", firstID))
		}
		if status() != "running" {
			t.Fatal("wake did not reuse the original container")
		}
		startedAt := func() string {
			return strings.TrimSpace(mustRun(t, "docker", "inspect", "--format", "{{.State.StartedAt}}", firstID))
		}
		lastStart := startedAt()
		envs[0].run(t, "stop", "web")
		child.crash(t, base)
		child = startLiveWatcher(t, envs[0])
		wait(func() bool { return lifecycle.GatewayPort(base) > 0 && get(1, "health") == sleepingReply })
		// Routes are published before the first watcher poll. Keep checking
		// through two five-second intervals. StartedAt also catches a brief
		// restart that finishes between samples.
		until := time.Now().Add(12 * time.Second)
		for {
			if got := get(0, ""); !strings.HasPrefix(got, "404 ") || sleeping(0) {
				t.Fatal("stopped route returned after watcher restart", got)
			}
			if status() != "exited" || startedAt() != lastStart {
				t.Fatal("watcher restarted a manually stopped container")
			}
			if time.Now().After(until) {
				break
			}
			time.Sleep(time.Second)
		}
		checkNoWakeURL(t, envs[0])
		checkStopped(1)
		t.Log("manual stop survived a second watcher crash")
	}
	envs[1].run(t, "down")
	if sleeping(1) || get(1, "") == "200 second" {
		t.Fatal("manual stop did not cancel wake")
	}
	t.Log("cold concurrent requests served volume data, isolated from the second project")
}
