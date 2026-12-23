//go:build enginevm && enginecli

package apple

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

// Only the built owner can write the journal or attach the disk.
func checkForegroundCycle(t *testing.T) {
	t.Run("before-arm", checkInterruptedSleep)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dir, "bundle")
	if out, err := exec.CommandContext(ctx, "../../../scripts/build-guest-trial.sh", bundle, os.Getenv("STACKFORK_VM_MKE2FS")).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	for _, mode := range []string{"resume", "stop", "changed"} {
		t.Run(mode, func(t *testing.T) { runForegroundCycle(t, bundle, mode) })
	}
}

func runForegroundCycle(t *testing.T, bundle, mode string) {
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
	prefix := fmt.Sprintf("http://127.0.0.1:%d/", port)
	journal := filepath.Join(base, p.manifest.Project, "guest-cycle")
	disk := filepath.Join(journal, "volume.img")
	inputs, err := filepath.EvalSymlinks(os.Getenv("STACKFORK_VM_INPUTS"))
	if err != nil {
		t.Fatal(err)
	}
	command := func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, filepath.Join(bundle, "stackfork-guest"), "cycle", "-boot-inputs", inputs, f.root, base)
		cmd.Dir = f.dir
		cmd.Env = []string{}
		return cmd
	}
	reject := func() {
		t.Helper()
		cmd := command()
		if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || string(out) != "guest probe failed\n" {
			t.Fatalf("expected refusal, got %v %q", err, out)
		}
	}
	blank := filepath.Join(bundle, "blank.img")
	pin, err := recovery.InspectDisk(ctx, blank)
	if err != nil || pin.Size != 32<<20 {
		t.Fatal("template", err)
	}
	if err := os.Rename(blank, blank+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blank, make([]byte, pin.Size), 0600); err != nil {
		t.Fatal(err)
	}
	reject()
	if _, err := os.Lstat(journal); !os.IsNotExist(err) {
		t.Fatal("bad template created a journal")
	}
	if err := os.Rename(blank+".saved", blank); err != nil {
		t.Fatal(err)
	}

	// There is no permission to format an existing directory, even
	// when it does not contain a journal yet.
	if err := os.Mkdir(journal, 0700); err != nil {
		t.Fatal(err)
	}
	reject()
	if err := os.Remove(journal); err != nil {
		t.Fatal("existing trial changed", err)
	}

	cmd := command()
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
				t.Errorf("cycle exit: %v %s", err, stderr.String())
			}
		}
	}()
	scanner := bufio.NewScanner(output)
	token := func() string {
		t.Helper()
		if !scanner.Scan() {
			t.Fatal("missing URL", scanner.Err())
		}
		token, ok := strings.CutPrefix(scanner.Text(), prefix)
		if b, err := hex.DecodeString(token); !ok || err != nil || len(b) != 16 {
			t.Fatal("wrong cycle URL")
		}
		return token
	}
	transport := &http.Transport{DisableKeepAlives: true}
	request := func(method, path string, code int, want string) {
		t.Helper()
		call, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(call, method, prefix+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := transport.RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(io.LimitReader(res.Body, 100))
		if err != nil || res.StatusCode != code || string(data) != want {
			t.Fatalf("cycle %s: %d %v", method, res.StatusCode, err)
		}
	}
	// Inspect a private copy without taking the writer lock from the
	// live owner or opening its disk while mounted.
	checkRecord := func(generation uint64, phase recovery.Phase) {
		t.Helper()
		const name = "volume-00000001"
		raw, err := os.ReadFile(filepath.Join(journal, name))
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
		store, err := recovery.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		want := recovery.Record{Key: recovery.Key{Project: [32]byte{1}, Volume: 1}, Generation: generation, Phase: phase}
		if got, err := store.Load(want.Key); err != nil || got != want {
			t.Fatal("cycle journal", got, err)
		}
	}
	write, read := token(), token()
	checkRecord(2, recovery.Ready)
	if write == read {
		t.Fatal("duplicate token")
	}
	request("GET", write, 404, "")
	request("PUT", write, 200, "api:"+write)
	request("PUT", write, 404, "")
	last := time.Now()
	request("GET", read, 200, "api:"+read)
	next := token()
	if next == write || next == read || time.Since(last) < time.Second {
		t.Fatal("premature or stale wake URL")
	}
	if lock, err := recovery.Open(journal); err == nil {
		lock.Close()
		t.Fatal("lost sleeping journal lock")
	}
	inspect := func() recovery.Disk {
		t.Helper()
		got, err := recovery.InspectDisk(ctx, disk)
		if err != nil || got.Size != pin.Size || got == pin {
			t.Fatal("detached disk", err)
		}
		return got
	}
	checkRecord(2, recovery.Sleeping)
	saved := inspect()
	request("PUT", write, 404, "")
	request("GET", read, 404, "")
	request("PUT", next, 404, "")
	checkRecord(2, recovery.Sleeping)
	if inspect() != saved {
		t.Fatal("rejected traffic changed the disk")
	}
	if mode != "resume" {
		if mode == "stop" {
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
		} else {
			// Change a byte outside the ext4 superblock. The owner must
			// reject the image before the next mount, even if it boots.
			file, err := os.OpenFile(disk, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			var b [1]byte
			_, err = file.ReadAt(b[:], 0)
			if err == nil {
				b[0] ^= 1
				_, err = file.WriteAt(b[:], 0)
			}
			if closeErr := file.Close(); err != nil || closeErr != nil {
				t.Fatal(err, closeErr)
			}
			changed := inspect()
			if changed == saved {
				t.Fatal("disk did not change")
			}
			saved = changed
			call, done := context.WithTimeout(ctx, 10*time.Second)
			defer done()
			req, err := http.NewRequestWithContext(call, "GET", prefix+next, nil)
			if err != nil {
				t.Fatal(err)
			}
			if res, err := transport.RoundTrip(req); err == nil {
				res.Body.Close()
				t.Fatal("received response after disk changed")
			}
		}
		if scanner.Scan() || scanner.Err() != nil {
			t.Fatal("unexpected output on abort", scanner.Err())
		}
		if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != 1 || stderr.String() != "guest probe failed\n" {
			t.Fatal("expected cycle failure", err, stderr.String())
		}
		if ports.Listening(port) || ports.Bound(port) || inspect() != saved {
			t.Fatal("listener retained or disk modified after abort")
		}
		checkRecord(3, recovery.Stopped)
		return
	}
	request("GET", next, 200, "api:"+next+":"+write)
	if !scanner.Scan() || scanner.Text() != "stopped" || scanner.Scan() || scanner.Err() != nil {
		t.Fatal("missing clean stop", scanner.Err())
	}
	if err := cmd.Wait(); err != nil || stderr.Len() != 0 {
		t.Fatal("cycle exit", err, stderr.String())
	}
	if ports.Listening(port) || ports.Bound(port) || p.current(f.root, base) != nil {
		t.Fatal("listener or preparation after exit")
	}
	checkRecord(3, recovery.Stopped)
	final := inspect()
	if final == saved {
		t.Fatal("disk generation did not advance")
	}
	if got, err := recovery.InspectDisk(ctx, blank); err != nil || got != pin {
		t.Fatal("template changed", err)
	}
	reject()
	if inspect() != final {
		t.Fatal("repeated cycle changed disk")
	}
	store, err := recovery.Open(journal)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	want := recovery.Record{Key: recovery.Key{Project: [32]byte{1}, Volume: 1}, Generation: 3, Phase: recovery.Stopped}
	if got, err := store.Load(want.Key); err != nil || got != want {
		t.Fatal("cycle journal", got, err)
	}
	t.Log("confirmed saved API value after idle, demand wake and final stop")
}

// Interrupt inspection after the first launcher exits but before the
// listener has an armed gate that could record the stop.
func checkInterruptedSleep(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := recovery.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	stopped, err := store.Create(recovery.Key{Project: [32]byte{1}, Volume: 1})
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Update(stopped, recovery.Starting)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := store.Update(first, recovery.Ready)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Update(ready, recovery.Sleeping); err != nil {
		t.Fatal(err)
	}
	o := probeOwner{store: store, disk: &cycleDisk{}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := o.resume(ctx, first, ""); err == nil {
		t.Fatal("accepted interrupted disk check")
	}
	want := first
	want.Phase = recovery.Stopped
	if got, err := store.Load(first.Key); err != nil || got != want {
		t.Fatal("abandoned sleep", got, err)
	}
}
