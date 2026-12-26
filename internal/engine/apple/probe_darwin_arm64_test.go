//go:build enginevm && enginecli

package apple

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

// Only the standalone process writes the journal, boots and stops the guest.
// Start it through the ordinary CLI and exercise both URLs from outside.
func checkForegroundProbe(t *testing.T) {
	f := newCheckout(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if out, err := f.stableCommand(ctx, "prepare", "--hostname", stableHost, "-f", "compose.yaml").CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	base := filepath.Join(f.dir, "stable")
	p, err := readPrepared(f.root, base)
	if err != nil {
		t.Fatal(err)
	}
	port := p.manifest.Ports[0].Host
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	journal := filepath.Join(base, p.manifest.Project, "guest-probe")
	bundle := filepath.Join(f.dir, "bundle")
	if out, err := exec.CommandContext(ctx, "../../../scripts/build-guest-trial.sh", bundle).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	inputs, err := filepath.EvalSymlinks(os.Getenv("STACKFORK_VM_INPUTS"))
	if err != nil {
		t.Fatal(err)
	}
	command := func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, filepath.Join(bundle, "stackfork-guest"), "probe", "-boot-inputs", inputs, f.root, base)
		cmd.Dir = f.dir
		cmd.Env = []string{}
		return cmd
	}
	reject := func() {
		t.Helper()
		cmd := command()
		out, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || string(out) != "guest probe failed\n" {
			t.Fatalf("expected probe refusal, got %v %q", err, out)
		}
		if _, err := os.Lstat(journal); !os.IsNotExist(err) {
			t.Fatal("refused probe wrote state")
		}
	}
	// A diskless build cannot provision a volume.
	cycle := command()
	cycle.Args[1] = "cycle"
	if out, err := cycle.CombinedOutput(); err == nil || cycle.ProcessState == nil || cycle.ProcessState.ExitCode() != 1 || string(out) != "guest probe failed\n" {
		t.Fatal("diskless cycle", err, string(out))
	}
	if _, err := os.Lstat(filepath.Join(base, p.manifest.Project, "guest-cycle")); !os.IsNotExist(err) {
		t.Fatal("diskless cycle wrote state")
	}
	launcher := filepath.Join(bundle, "launcher")
	if err := os.Rename(launcher, launcher+".saved"); err != nil {
		t.Fatal(err)
	}
	reject()
	if err := os.WriteFile(launcher, []byte("changed"), 0700); err != nil {
		t.Fatal(err)
	}
	reject()
	if err := os.Rename(launcher+".saved", launcher); err != nil {
		t.Fatal(err)
	}
	held, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	reject()
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}

	helper, err := os.ReadFile(filepath.Join(bundle, "stackfork-guest"))
	if err != nil {
		t.Fatal(err)
	}
	pin := digest(helper)
	foreground := func(hash string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, f.cli, "doctor", "--guest-probe", f.root, base, bundle, hash, inputs)
		cmd.Dir = f.root
		cmd.Env = []string{}
		return cmd
	}
	if out, err := foreground(digest([]byte("wrong"))).CombinedOutput(); err == nil || string(out) != "stackfork: guest API probe failed\n" {
		t.Fatal("expected a digest mismatch to stop the probe")
	}
	if _, err := os.Lstat(journal); !os.IsNotExist(err) {
		t.Fatal("digest mismatch wrote state")
	}

	checkStopped := func(generation uint64) {
		t.Helper()
		if ports.Listening(port) || ports.Bound(port) || p.current(f.root, base) != nil {
			t.Fatal("listener or preparation after exit")
		}
		store, err := recovery.Open(journal)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		want := recovery.Record{Key: recovery.Key{Project: [32]byte{1}, Volume: 1}, Generation: generation, Phase: recovery.Stopped}
		if got, err := store.Load(want.Key); err != nil || got != want {
			t.Fatal("probe journal", got, err)
		}
	}
	// Stop our own fresh supervisor before sending any service request.
	// Its first two URLs must remain invalid on the next explicit start.
	interrupted := foreground(pin)
	old, err := interrupted.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := interrupted.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if interrupted.ProcessState == nil {
			old.Close()
			interrupted.Wait()
		}
	}()
	before := bufio.NewScanner(old)
	prefix := "http://" + addr + "/"
	var stale [2]string
	for i := range stale {
		if !before.Scan() || !strings.HasPrefix(before.Text(), prefix) {
			t.Fatal("missing URL before stop")
		}
		stale[i] = before.Text()
	}
	if err := interrupted.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if before.Scan() || before.Err() != nil {
		t.Fatal("incomplete probe reported success")
	}
	if err := interrupted.Wait(); err == nil || interrupted.ProcessState.ExitCode() != 1 {
		t.Fatal("wrong interrupted exit", err)
	}
	checkStopped(2)

	cmd := foreground(pin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			output.Close()
			if err := cmd.Wait(); err != nil {
				t.Errorf("foreground exit: %v %s", err, stderr.String())
			}
		}
	}()
	scanner := bufio.NewScanner(output)

	var paths [2]string
	for i := range paths {
		if !scanner.Scan() {
			t.Fatal("missing probe URL", scanner.Err())
		}
		paths[i] = scanner.Text()
		token, ok := strings.CutPrefix(paths[i], prefix)
		if b, err := hex.DecodeString(token); !ok || err != nil || len(b) != 16 {
			t.Fatal("wrong probe URL")
		}
	}
	if paths[0] == paths[1] {
		t.Fatal("repeated probe URL")
	}
	if lock, err := recovery.Open(journal); err == nil {
		lock.Close()
		t.Fatal("journal not held during probe")
	}
	transport := &http.Transport{DisableKeepAlives: true}
	request := func(method, host, url string, code int, want string) {
		t.Helper()
		call, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(call, method, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		res, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(io.LimitReader(res.Body, 100))
		if err != nil || res.StatusCode != code || string(data) != want {
			t.Fatalf("probe GET: %d %v", res.StatusCode, err)
		}
	}
	get := func(url string, code int, want string) {
		t.Helper()
		request(http.MethodGet, addr, url, code, want)
	}
	request(http.MethodPost, addr, paths[0], 404, "")
	request(http.MethodGet, "other.localhost", paths[0], 404, "")
	for _, path := range stale {
		get(path, 404, "")
	}
	get(prefix+"wrong", 404, "")
	get(paths[0], 200, "api:"+strings.TrimPrefix(paths[0], prefix))
	get(paths[0], 404, "")
	get(paths[1], 200, "api:"+strings.TrimPrefix(paths[1], prefix))
	if !scanner.Scan() || scanner.Text() != "stopped" || scanner.Scan() || scanner.Err() != nil {
		t.Fatal("missing clean shutdown", scanner.Err())
	}
	if err := cmd.Wait(); err != nil || stderr.Len() != 0 {
		t.Fatal("probe exit", err, stderr.String())
	}
	checkStopped(3)
	t.Log("CLI probe stopped before traffic, restarted, rejected old URLs and served both reads")
}
