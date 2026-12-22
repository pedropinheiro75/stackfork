package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
)

// Keep the supervised dashboard's stdin open. Only the test's child
// process may be killed. Its private startup line goes to the null device.
type liveWatcher struct {
	cmd *exec.Cmd
	in  io.WriteCloser
}

func startLiveWatcher(t *testing.T, li liveInstance) *liveWatcher {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), li.binary, li.cli("dashboard", "--supervised")...)
	cmd.Dir = li.root
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		in.Close()
		t.Fatal(err)
	}
	return &liveWatcher{cmd: cmd, in: in}
}

func (w *liveWatcher) close(t *testing.T) {
	t.Helper()
	if w.cmd.ProcessState != nil {
		return
	}
	w.in.Close()
	timer := time.AfterFunc(30*time.Second, func() { w.cmd.Process.Kill() })
	defer timer.Stop()
	if err := w.cmd.Wait(); err != nil {
		t.Error("stopping supervised dashboard", err)
	}
}

func (w *liveWatcher) crash(t *testing.T, base string) {
	t.Helper()
	port := lifecycle.GatewayPort(base)
	if port == 0 {
		t.Fatal("missing live gateway before crash")
	}
	if err := w.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := w.cmd.Wait(); err == nil || w.cmd.ProcessState == nil {
		t.Fatal("expected abrupt dashboard exit", err)
	}
	b, err := os.ReadFile(filepath.Join(base, "idle-port"))
	if err != nil || strings.TrimSpace(string(b)) != fmt.Sprint(port) || lifecycle.GatewayPort(base) != 0 {
		t.Fatal("expected a stale port file with no active watcher", err)
	}
}

// Check the CLI against the saved state while both projects are asleep.
// A stale gateway file alone must never advertise a wake URL.
func checkSleepingCLI(t *testing.T, envs []liveInstance, dirs, hosts []string, port int, available bool) {
	t.Helper()
	var inv inventory.Inventory
	if err := json.Unmarshal([]byte(envs[0].run(t, "list", "--json")), &inv); err != nil || !inv.Docker.Deferred || len(inv.Instances) != len(envs) {
		t.Fatal("sleeping inventory did not defer Docker", err)
	}
	for i, li := range envs {
		want := ""
		if available {
			want = fmt.Sprintf("http://%s:%d", hosts[i], port)
		}
		found := false
		for _, item := range inv.Instances {
			if item.Project == filepath.Base(dirs[i]) {
				found = item.Sleeping && !item.IdlePending && item.WakeURL == want
			}
		}
		if !found {
			t.Fatal("wrong sleeping inventory", i)
		}
		if available {
			if strings.TrimSpace(li.run(t, "open", "--print")) != want {
				t.Fatal("wrong wake URL", i)
			}
		} else {
			checkNoWakeURL(t, li)
		}
	}
}

func checkNoWakeURL(t *testing.T, li liveInstance) {
	t.Helper()
	out, err := tryRun(li.binary, li.cli("open", "--print")...)
	if err == nil || strings.Contains(out, "http://") || !strings.Contains(out, "not running") {
		t.Fatal("expected open to refuse the unavailable route", err)
	}
}

func savedSleep(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "idle.json"))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func checkSavedSleep(t *testing.T, dirs []string, saved [][]byte) {
	t.Helper()
	for i, dir := range dirs {
		if !bytes.Equal(saved[i], savedSleep(t, dir)) {
			t.Fatal("lookup or watcher restart changed sleep intent", i)
		}
	}
}
