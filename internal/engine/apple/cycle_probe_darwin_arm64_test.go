//go:build enginevm && enginecli

package apple

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

// Only the built owner can write the journal or attach the disk.
func checkForegroundCycle(t *testing.T) {
	t.Run("before-arm", checkInterruptedSleep)
	t.Run("phases", checkCyclePhases)
	t.Run("warm-admission", checkWarmAdmission)
	t.Run("receipt", checkReceipt)
	t.Run("checkpoint", checkCheckpoint)
	t.Run("read-admission", checkReadAdmission)
	bundle := buildCycleBundle(t)
	for _, mode := range []string{
		"resume", "stop", "changed", "handoff", "handoff-recover", "handoff-reads", "handoff-reads-session", "handoff-reads-session-recover", "handoff-reads-stop", "handoff-reads-recover",
		"handoff-reads-checkpoint", "handoff-reads-cancel", "handoff-reads-renew", "handoff-reads-renew-stop", "handoff-reads-renew-changed", "loss", "loss-stop",
		"repeat", "repeat-warm-stop", "repeat-stop", "repeat-changed",
		"repeat-idle", "repeat-active", "repeat-idle-stop", "repeat-recover", "repeat-cancel", "repeat-manual", "repeat-failed-stop",
	} {
		t.Run(mode, func(t *testing.T) { runForegroundCycle(t, newCheckout(t), bundle, mode, nil) })
	}
}

func buildCycleBundle(t *testing.T) string {
	t.Helper()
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
	return bundle
}

// checkCycleRecord inspects a private copy without taking the writer lock
// from the live owner or opening its disk while mounted.
func checkCycleRecord(t *testing.T, journal string, generation uint64, phase recovery.Phase) {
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

func runForegroundCycle(t *testing.T, f checkoutFixture, bundle, mode string, transfer *valueTransfer) {
	session := mode == "handoff-reads-session" || mode == "handoff-reads-session-recover" || mode == "foreground-session"
	cancelInstead := mode == "foreground-cancel" || mode == "handoff-reads-cancel"
	checkpoint := cancelInstead || mode == "handoff-reads-checkpoint" || mode == "foreground-checkpoint"
	renew := checkpoint || strings.HasPrefix(mode, "handoff-reads-renew") || mode == "foreground-renew"
	readURL := renew || session || mode == "foreground-reads" || strings.HasPrefix(mode, "handoff-reads")
	// Lose the sleeping owner, then cancel its receipt instead of recovering.
	cancelReceipt := mode == "repeat-cancel" || mode == "foreground-cancel-recovery"
	handoffRecovery := mode == "foreground-cancel-recovery" || mode == "handoff-reads-session-recover" || mode == "handoff-reads-stop" || mode == "handoff-reads-recover" || mode == "handoff-recover" || mode == "foreground-recover" || mode == "foreground-manual"
	limit := 3 * time.Minute
	if handoffRecovery || readURL || cancelReceipt {
		// Allow for refusal checks, the longer handoff and a possible second bind.
		limit = 6 * time.Minute
	}
	ctx, cancel := context.WithTimeout(t.Context(), limit)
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
	invocation := "cycle"
	repeat := readURL || handoffRecovery || strings.HasPrefix(mode, "repeat")
	if repeat {
		invocation = "repeat"
	}
	loss := mode == "loss" || mode == "loss-stop"
	if loss {
		invocation = "rehearse-loss"
	}
	var record string
	if strings.HasPrefix(mode, "foreground") && transfer == nil {
		t.Fatal("missing Docker transfer")
	}
	if strings.HasPrefix(mode, "handoff") || transfer != nil {
		invocation = "handoff"
		if transfer == nil {
			transfer = &valueTransfer{project: p.manifest.Project, port: p.manifest.Ports[0], value: strings.Repeat("ab", 16)}
		}
		record = fmt.Sprintf("%s %s %d %d %s\n", transfer.project, transfer.port.Service, transfer.port.Host, transfer.port.Target, transfer.value)
	}
	failedStop := mode == "repeat-failed-stop"
	recoverable := handoffRecovery || mode == "repeat-recover" || mode == "repeat-cancel" || mode == "repeat-manual" || failedStop
	skipWarm := recoverable && !session || mode == "repeat-idle" || mode == "repeat-idle-stop"
	// The loss case kills the owner itself, so start it directly and
	// recover through the CLI. The manual case uses the CLI throughout.
	manualHandoff := mode == "handoff-reads-stop" || mode == "foreground-manual"
	recoverCLI := mode == "repeat-recover" || mode == "repeat-cancel" || mode == "repeat-manual" || handoffRecovery || checkpoint
	handoffCLI := invocation == "handoff" && (!handoffRecovery || manualHandoff)
	throughCLI := handoffCLI || mode == "repeat-idle" || mode == "repeat-active" || mode == "repeat-idle-stop" || mode == "repeat-manual"
	var helperPin string
	failure := "guest probe failed\n"
	refusal := "guest handoff refused\n"
	if throughCLI || recoverCLI {
		helper, err := os.ReadFile(filepath.Join(bundle, "stackfork-guest"))
		if err != nil {
			t.Fatal(err)
		}
		helperPin = digest(helper)
		if handoffCLI {
			failure = "stackfork: guest API handoff failed\n"
			refusal = failure
		} else if throughCLI {
			failure = "stackfork: guest API idle trial failed\n"
		}
	}
	command := func() *exec.Cmd {
		if throughCLI {
			flag := "--guest-idle"
			if handoffCLI {
				flag = "--guest-handoff"
			} else if recoverable {
				flag = "--guest-recoverable"
			}
			args := []string{"doctor", flag}
			if handoffCLI && readURL {
				args = append(args, "--read-url")
			}
			if handoffCLI && recoverable {
				args = append(args, "--recoverable")
			}
			if checkpoint {
				args = append(args, "--checkpoint-after", "3")
			}
			args = append(args, f.root, base, bundle, helperPin, inputs)
			cmd := exec.CommandContext(ctx, f.cli, args...)
			if handoffCLI {
				cmd.Stdin = strings.NewReader(record)
			}
			cmd.Dir = f.root
			cmd.Env = []string{}
			return cmd
		}
		args := []string{invocation}
		if readURL {
			args = append(args, "-read-url")
		}
		if recoverable {
			args = append(args, "-recoverable")
		}
		if invocation == "repeat" && skipWarm {
			args = append(args, "-auto-idle")
		}
		args = append(args, "-boot-inputs", inputs, f.root, base)
		cmd := exec.CommandContext(ctx, filepath.Join(bundle, "stackfork-guest"), args...)
		cmd.Dir = f.dir
		cmd.Env = []string{}
		if invocation == "handoff" {
			cmd.Stdin = strings.NewReader(record)
		}
		return cmd
	}
	if checkpoint {
		for _, flags := range [][]string{
			{"-checkpoint-after", "2"},
			{"-read-url", "-checkpoint-after", "1"},
			{"-read-url", "-checkpoint-after", "2", "-recoverable"},
			{"-read-url", "-checkpoint-after", "2", "-checkpoint-after", "3"},
		} {
			// Keep testing the standalone helper's parser independently.
			args := append([]string{"handoff"}, flags...)
			args = append(args, "-boot-inputs", inputs, f.root, base)
			c := exec.CommandContext(ctx, filepath.Join(bundle, "stackfork-guest"), args...)
			c.Dir, c.Env = f.dir, []string{}
			c.Stdin = strings.NewReader(record)
			if out, err := c.CombinedOutput(); err == nil || c.ProcessState == nil || c.ProcessState.ExitCode() != 2 || !bytes.HasPrefix(out, []byte("usage:")) {
				t.Fatal("accepted invalid checkpoint flags", flags)
			}
			if _, err := os.Lstat(journal); !os.IsNotExist(err) {
				t.Fatal("invalid flags created a journal")
			}
		}
	}
	if transfer != nil {
		refuse := func(input string) {
			t.Helper()
			cmd := command()
			cmd.Stdin = strings.NewReader(input)
			if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || string(out) != refusal {
				t.Fatalf("expected explicit handoff refusal, got %v %q", err, out)
			}
			if _, err := os.Lstat(journal); !os.IsNotExist(err) {
				t.Fatal("invalid transfer created state")
			}
		}
		if mode == "foreground-refusal" {
			if transfer.project == p.manifest.Project {
				t.Fatal("refusal case has a valid owner")
			}
			refuse(record)
			t.Log("foreground owner refused a foreign project before launch")
			return
		}
		if transfer.project != p.manifest.Project || transfer.port != p.manifest.Ports[0] {
			t.Fatal("prepared identity changed before handoff")
		}
		for _, invalid := range []string{"", "other-" + record, strings.Replace(record, " api ", " web ", 1),
			strings.Replace(record, fmt.Sprintf(" %d ", port), " 0 ", 1), strings.Replace(record, " 18080 ", " 18081 ", 1),
			record[:len(record)-2] + "\n", record + "x", strings.Repeat("x", 257), record[:len(record)-2] + "z\n", record[:len(record)-2] + "A\n"} {
			if invalid == record {
				t.Fatal("invalid input control did not change")
			}
			refuse(invalid)
		}
		// A complete-looking line without EOF must not grant a launch.
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		if _, err := io.WriteString(w, record); err != nil {
			t.Fatal(err)
		}
		cmd := command()
		cmd.Stdin = r
		if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || string(out) != refusal {
			t.Fatal("expected a bounded refusal without EOF", err)
		}
		if _, err := os.Lstat(journal); !os.IsNotExist(err) {
			t.Fatal("unfinished record created state")
		}
	}
	reject := func() {
		t.Helper()
		cmd := command()
		if out, err := cmd.CombinedOutput(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 1 || string(out) != failure {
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

	started := time.Now()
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
		if transfer != nil && token == transfer.value {
			t.Fatal("transferred data used as URL")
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
		if err != nil || res.StatusCode != code || string(data) != want || len(res.Header.Values("Stackfork-Read")) != 0 {
			t.Fatalf("cycle %s: %d %v", method, res.StatusCode, err)
		}
	}
	checkRecord := func(generation uint64, phase recovery.Phase) {
		t.Helper()
		checkCycleRecord(t, journal, generation, phase)
	}
	write, read := token(), token()
	if readURL {
		request("HEAD", write, 404, "")
		request("HEAD", read, 404, "")
	}
	checkRecord(2, recovery.Ready)
	if write == read {
		t.Fatal("duplicate token")
	}
	request("GET", write, 404, "")
	value := write
	if transfer != nil {
		value = transfer.value
		t.Logf("prepared foreground handoff on port %d after %s", port, time.Since(started))
	}
	request("PUT", write, 200, "api:"+value)
	request("PUT", write, 404, "")
	last := time.Now()
	request("GET", read, 200, "api:"+read)
	next := token()
	if next == write || next == value || next == read || (!loss && time.Since(last) < time.Second) {
		t.Fatal("premature or stale wake URL")
	}
	if lock, err := recovery.Open(journal); err == nil {
		lock.Close()
		t.Fatal("lost foreground journal lock")
	}
	var original os.FileInfo
	inspect := func() recovery.Disk {
		t.Helper()
		got, err := recovery.InspectDisk(ctx, disk)
		if err != nil || got.Size != pin.Size || got == pin {
			t.Fatal("detached disk", err)
		}
		st, err := os.Lstat(disk)
		if err != nil || st.Sys().(*syscall.Stat_t).Nlink != 1 {
			t.Fatal("disk still linked to a boot", err)
		}
		if original == nil {
			original = st
		} else if !os.SameFile(original, st) {
			t.Fatal("replaced trial disk")
		}
		return got
	}
	var saved recovery.Disk
	if loss {
		// The new process must already be Ready before the client
		// sends anything. Its disk is mounted and cannot be inspected.
		checkRecord(3, recovery.Ready)
	} else {
		checkRecord(2, recovery.Sleeping)
		saved = inspect()
	}
	request("PUT", write, 404, "")
	request("GET", read, 404, "")
	request("PUT", next, 404, "")
	if loss {
		checkRecord(3, recovery.Ready)
	} else {
		checkRecord(2, recovery.Sleeping)
		if inspect() != saved {
			t.Fatal("rejected traffic changed the disk")
		}
	}
	var reads *trialReader
	if readURL {
		reads = &trialReader{session: session, url: prefix + next, value: value, transport: transport}
		reads.wait(ctx, t, "first")
		reads.rejectOther(ctx, t)
		reads.refuse(ctx, t, 409, "", "warm")
		reads.refuse(ctx, t, 409, "", "first", "first")
		reads.wait(ctx, t, "first")
		checkRecord(2, recovery.Sleeping)
		if inspect() != saved {
			t.Fatal("unrelated traffic changed the disk")
		}
	}
	turn := func(event string) string {
		t.Helper()
		if !readURL {
			return token()
		}
		// Only receipt tests still need the owner's output during the trial.
		if !recoverable {
			if event == "warm" {
				reads.wait(ctx, t, "warm")
			} else {
				reads.wait(ctx, t, "final")
			}
			return next
		}
		if !scanner.Scan() || scanner.Text() != event {
			t.Fatal("missing read event", event)
		}
		return next
	}
	get := func(path, turn string) {
		t.Helper()
		if reads != nil {
			reads.read(ctx, t, turn)
			return
		}
		request("GET", path, 200, "api:"+path+":"+value)
	}
	generation := uint64(3)
	// These runs call the helper itself, because its diagnostics tell a
	// refusal from a line that was not printed. The CLI hides the difference.
	direct := serveHelper{
		statusTrial: statusTrial{root: f.root, base: base},
		ctx:         ctx, work: f.dir, bundle: bundle, kernel: inputs,
	}
	warmStop := mode == "repeat-warm-stop"
	reopen := "recover"
	recoverCmd := func(code string) *exec.Cmd {
		var c *exec.Cmd
		if recoverCLI && (reopen == "recover" || reopen == "verify-recovery" || reopen == "cancel-recovery") {
			args := []string{"doctor", "--guest-recover"}
			if action, ok := strings.CutSuffix(reopen, "-recovery"); ok {
				args = append(args, action)
			}
			args = append(args, f.root, base, bundle, helperPin, inputs)
			c = exec.CommandContext(ctx, f.cli, args...)
			c.Dir = f.root
		} else if checkpoint {
			action := strings.TrimSuffix(reopen, "-checkpoint")
			c = exec.CommandContext(ctx, f.cli, "doctor", "--guest-checkpoint", action, f.root, base, bundle, helperPin, inputs)
			c.Dir = f.root
		} else {
			c = exec.CommandContext(ctx, filepath.Join(bundle, "stackfork-guest"), reopen, "-boot-inputs", inputs, f.root, base)
			c.Dir = f.dir
		}
		c.Stdin = strings.NewReader(code + "\n")
		c.Env = []string{}
		return c
	}
	refuse := func(code string) {
		t.Helper()
		c := recoverCmd(code)
		want := "guest probe failed\n"
		if recoverCLI && reopen == "recover" {
			want = "stackfork: guest API recovery failed\n"
		} else if recoverCLI && reopen == "verify-recovery" {
			want = "stackfork: guest API recovery receipt not verified\n"
		} else if recoverCLI && reopen == "cancel-recovery" {
			want = "stackfork: guest API recovery cancellation not confirmed\n"
		} else if checkpoint {
			want = "stackfork: guest API checkpoint failed\n"
		}
		if out, err := c.CombinedOutput(); err == nil || c.ProcessState.ExitCode() != 1 || string(out) != want {
			t.Fatalf("unexpected recovery result %v", err)
		}
	}
	// A check or a cancellation must refuse whatever recovery refuses. The
	// repeat and receipt cancellation cases cover this without adding
	// commands to every handoff.
	refuseRecovery := func(code string) {
		t.Helper()
		if cancelReceipt || strings.HasPrefix(mode, "repeat-") {
			reopen = "verify-recovery"
			refuse(code)
			reopen = "cancel-recovery"
			refuse(code)
			reopen = "recover"
		}
		refuse(code)
	}
	// Each replacement process gets a new URL and exactly one GET.
	freshOwner := func(code string, asleep uint64, proof string, old ...string) string {
		t.Helper()
		cmd = recoverCmd(code)
		cmd.Stderr = &stderr
		output, err = cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		scanner = bufio.NewScanner(output)
		reads = nil
		fresh := token()
		for _, stale := range old {
			if fresh == stale {
				t.Fatal("reused a prior URL")
			}
			request("GET", stale, 404, "")
		}
		request("HEAD", fresh, 404, "")
		request("PUT", fresh, 404, "")
		checkRecord(asleep, recovery.Sleeping)
		if inspect() != saved {
			t.Fatal("premature attach")
		}
		if _, err := os.Lstat(filepath.Join(journal, proof)); !os.IsNotExist(err) {
			t.Fatal("proof still available")
		}
		return fresh
	}
	checkpointProof := filepath.Join(journal, "checkpoint-proof")
	checkSpentCheckpoint := func(generation uint64) {
		t.Helper()
		checkRecord(generation, recovery.Stopped)
		if _, err := os.Lstat(checkpointProof); !os.IsNotExist(err) {
			t.Fatal("expected checkpoint proof to be absent", err)
		}
	}
	var receipt string
	var cold, warm time.Duration
	if renew {
		counts := []int{3, 1, 5}
		if mode == "handoff-reads-renew-stop" || mode == "handoff-reads-renew-changed" {
			counts = counts[:2]
		}
		saved = reads.renewSessions(ctx, t, counts, checkpoint, scanner, checkRecord, inspect, saved)
		generation += uint64(len(counts))
		if checkpoint {
			if !scanner.Scan() {
				t.Fatal("missing checkpoint", scanner.Err())
			}
			var ok bool
			receipt, ok = strings.CutPrefix(scanner.Text(), "checkpoint ")
			if b, err := hex.DecodeString(receipt); !ok || err != nil || len(b) != 32 {
				t.Fatal("invalid checkpoint")
			}
			if scanner.Scan() || scanner.Err() != nil || cmd.Wait() != nil || stderr.Len() != 0 || ports.Listening(port) {
				t.Fatal("checkpoint owner did not exit cleanly and release the listener")
			}
			checkRecord(generation-1, recovery.Sleeping)
			after := inspect()
			if after == saved {
				t.Fatal("last session did not advance the disk")
			}
			saved = after
			proofFile, err := os.Lstat(checkpointProof)
			if err != nil {
				t.Fatal(err)
			}
			contents, err := boundedFile(checkpointProof, true, 64)
			if err != nil || len(contents) != 64 {
				t.Fatal("invalid checkpoint proof", err)
			}
			refuse(receipt) // A checkpoint is not a lost-owner receipt.
			reopen = "verify-recovery"
			refuse(receipt)
			reopen = "cancel-recovery"
			refuse(receipt)
			verify := func() {
				t.Helper()
				reopen = "verify-checkpoint"
				c := recoverCmd(receipt)
				var diagnostic bytes.Buffer
				c.Stderr = &diagnostic
				out, err := c.Output()
				if err != nil || diagnostic.Len() != 0 || string(out) != "checkpoint verified\n" {
					t.Fatal("verify retained checkpoint", err)
				}
				current, err := os.Lstat(checkpointProof)
				if err != nil || !os.SameFile(proofFile, current) {
					t.Fatal("verification changed checkpoint proof file")
				}
				if got, err := boundedFile(checkpointProof, true, 64); err != nil || !bytes.Equal(got, contents) {
					t.Fatal("verification changed checkpoint proof contents")
				}
				if !current.ModTime().Equal(proofFile.ModTime()) {
					t.Fatal("verification changed checkpoint proof modification time")
				}
				checkRecord(generation-1, recovery.Sleeping)
				if inspect() != saved || p.current(f.root, base) != nil {
					t.Fatal("verification changed disk or preparation")
				}
			}
			verify()
			putBack := keepReceipt(t, checkpointProof)
			refuseCheckpoint := func(code string) {
				t.Helper()
				reopen = "verify-checkpoint"
				refuse(code)
				reopen = "cancel-checkpoint"
				refuse(code)
				reopen = "resume"
				refuse(code)
			}
			refuseCheckpoint(strings.Repeat("0", 64))
			// An active writer blocks even the correct receipt with an intact proof.
			func() {
				lock, err := recovery.OpenCommitted(journal)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
				refuseCheckpoint(receipt)
			}()
			flipByte(t, disk)
			refuseCheckpoint(receipt)
			flipByte(t, disk)
			if inspect() != saved {
				t.Fatal("refusal changed checkpoint")
			}
			source := filepath.Join(f.root, "compose.yaml")
			flipByte(t, source)
			refuseCheckpoint(receipt)
			flipByte(t, source)

			// Only resume may probe the occupied port. Drain its connection
			// before checking verification and cancellation together.
			ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			reopen = "resume"
			refuse(receipt)
			if err := ln.SetDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			conn, err := ln.Accept()
			if err != nil {
				t.Fatal("expected resume to check the port", err)
			}
			conn.Close()
			if mode == "handoff-reads-checkpoint" {
				t.Run("blocked output", func(t *testing.T) {
					checkBlockedReceipt(t, direct, "verify-checkpoint", receipt)
				})
			}
			verify()
			if cancelInstead {
				reopen = "cancel-checkpoint"
				if out, err := recoverCmd(receipt).CombinedOutput(); err != nil || string(out) != "stopped\n" {
					t.Fatal("checkpoint cancellation", err)
				}
			}
			if err := ln.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			if conn, err := ln.Accept(); err == nil {
				conn.Close()
				t.Fatal("verification or cancellation contacted the listener")
			} else if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatal(err)
			}
			if err := ln.Close(); err != nil {
				t.Fatal(err)
			}
			t.Log("verified retained checkpoint after refused resume without contacting the listener")
			if cancelInstead {
				checkSpentCheckpoint(generation - 1)
				refuseCheckpoint(receipt)
				checkSpentCheckpoint(generation - 1)
				if inspect() != saved || p.current(f.root, base) != nil || ports.Listening(port) {
					t.Fatal("cancellation changed checkpoint disk, preparation or listener")
				}
				t.Log("checkpoint cancelled with port occupied and no connection, disk unchanged, stopped without proof after three refused replays")
				if mode == "handoff-reads-cancel" {
					// A cancellation saves its stop before the line. A resume
					// spends the proof before the URL and must then stop the
					// generation that it armed. Neither may be undone when the
					// helper cannot print the line. The listener above is closed,
					// so resume can take the port.
					for _, tc := range []struct {
						name    string
						stopped uint64
						check   func(*testing.T)
					}{
						{"failed output", generation - 1, func(t *testing.T) {
							checkFailedReceipt(t, direct, "cancel-checkpoint", receipt)
						}},
						{"blocked output", generation - 1, func(t *testing.T) {
							checkBlockedReceipt(t, direct, "cancel-checkpoint", receipt)
						}},
						{"failed resume output", generation, func(t *testing.T) {
							checkFailedReopen(t, direct, "resume", receipt, checkpointProof)
						}},
						{"blocked resume output", generation, func(t *testing.T) {
							checkBlockedReopen(t, direct, "resume", receipt, checkpointProof)
						}},
					} {
						ran := false
						t.Run(tc.name, func(t *testing.T) {
							ran = true
							putBack(t)
							checkCycleRecord(t, journal, generation-1, recovery.Sleeping)
							tc.check(t)
						})
						// Run also returns true for a case that -run leaves out.
						// Its receipt was not put back, so there is no new stop.
						if !ran {
							continue
						}
						// The case has already waited for its helper to exit.
						checkReopenReleased(t, journal, port)
						checkSpentCheckpoint(tc.stopped)
						refuseCheckpoint(receipt)
						checkSpentCheckpoint(tc.stopped)
						if inspect() != saved || p.current(f.root, base) != nil {
							t.Fatal("unprinted line changed checkpoint disk or preparation")
						}
					}
				}
				return
			}
			reopen = "resume"
			next = freshOwner(receipt, generation-1, "checkpoint-proof", write, read, next)
		}
	} else if repeat {
		start := time.Now()
		get(next, "first")
		cold = time.Since(start)
		start = time.Now()
		active := turn("warm")
		if !readURL && (active == next || active == write || active == read) {
			t.Fatal("repeated warm token")
		}
		checkRecord(3, recovery.Ready)
		if !readURL {
			request("GET", next, 404, "")
		}
		request("PUT", active, 404, "")
		if !warmStop {
			if !skipWarm {
				if mode == "repeat-active" {
					// A successful turn must move the next sleep deadline.
					time.Sleep(300 * time.Millisecond)
				}
				start = time.Now()
				get(active, "warm")
				warm = time.Since(start)
				if session {
					count := 9
					if mode == "handoff-reads-session" {
						count = 32
					}
					previous := "warm"
					for n := 2; n < count; n++ {
						label := fmt.Sprintf("warm-%d", n)
						reads.wait(ctx, t, label)
						reads.refuse(ctx, t, 409, "", previous)
						reads.refuse(ctx, t, 409, "")
						reads.read(ctx, t, label)
						previous = label
					}
					if len(reads.seen) != count {
						t.Fatal("missing session replies")
					}
					if count == 32 {
						reads.wait(ctx, t, "busy")
						reads.refuse(ctx, t, 503, "busy", previous)
					} else {
						reads.wait(ctx, t, "warm-9")
					}
					t.Logf("%d distinct replies on generation 3", count)
				} else if reads != nil {
					reads.wait(ctx, t, "busy")
					reads.refuse(ctx, t, 503, "busy", "warm")
				}
				checkRecord(3, recovery.Ready)
			}
			if recoverable {
				if !scanner.Scan() || !strings.HasPrefix(scanner.Text(), "receipt ") {
					t.Fatal("missing recovery receipt")
				}
				receipt = strings.TrimPrefix(scanner.Text(), "receipt ")
				if b, err := hex.DecodeString(receipt); err != nil || len(b) != 32 {
					t.Fatal("bad receipt")
				}
			}
			again := turn("sleeping")
			if time.Since(start) < time.Second || (!readURL && (again == active || again == next || again == write || again == read)) {
				t.Fatal("premature or stale second wake URL")
			}
			checkRecord(3, recovery.Sleeping)
			if lock, err := recovery.Open(journal); err == nil {
				lock.Close()
				t.Fatal("lost journal between wakes")
			}
			before := saved
			saved = inspect()
			if saved == before {
				t.Fatal("first wake did not advance the disk")
			}
			stalePaths := []string{write, read}
			if !readURL {
				stalePaths = append(stalePaths, next, active)
			} else {
				reads.rejectOther(ctx, t)
				reads.refuse(ctx, t, 409, "", "warm")
				if session {
					reads.refuse(ctx, t, 409, "")
				}
				reads.wait(ctx, t, "final")
				t.Log("late warm GET left the final wake available")
			}
			for _, stale := range stalePaths {
				request("GET", stale, 404, "")
			}
			request("PUT", again, 404, "")
			checkRecord(3, recovery.Sleeping)
			if inspect() != saved {
				t.Fatal("rejected request changed the sleeping disk")
			}
			firstWake := next
			generation, next = 4, again
			if recoverable {
				proof, err := os.ReadFile(filepath.Join(journal, "wake-proof"))
				if err != nil || string(proof) != digest([]byte(value)) {
					t.Fatal("wrong saved value verifier", err)
				}
				refuseRecovery(receipt) // The first owner still holds the journal.
				if mode == "repeat-manual" || mode == "foreground-manual" || mode == "handoff-reads-stop" || failedStop {
					gen, phase := uint64(4), recovery.Stopped
					if failedStop {
						// Refuse creation of pending in this disposable journal only.
						if err := os.Chmod(journal, 0500); err != nil {
							t.Fatal(err)
						}
						defer os.Chmod(journal, 0700)
						gen, phase = 3, recovery.Sleeping
					}
					if err := cmd.Process.Signal(os.Interrupt); err != nil {
						t.Fatal(err)
					}
					if scanner.Scan() || scanner.Err() != nil || cmd.Wait() == nil || cmd.ProcessState.ExitCode() != 1 {
						t.Fatal("manual stop failed")
					}
					if failedStop {
						if err := os.Chmod(journal, 0700); err != nil {
							t.Fatal(err)
						}
					}
					checkRecord(gen, phase)
					if proof, err := os.ReadFile(filepath.Join(journal, "wake-proof")); err != nil || len(proof) != 0 {
						t.Fatal("recovery proof survived stop", err)
					}
					refuseRecovery(receipt)
					checkRecord(gen, phase)
					if ports.Listening(port) || ports.Bound(port) || inspect() != saved {
						t.Fatal("changed after manual stop")
					}
					t.Log("refused recovery after manual stop and released the original port")
					return
				}
				loseSleepingOwner(t, cmd, disk, port, saved, receipt, refuseRecovery)
				reopen = "cancel-checkpoint"
				refuse(receipt) // A recovery receipt cannot cancel a checkpoint.
				reopen = "recover"
				checkRecord(3, recovery.Sleeping)
				if inspect() != saved {
					t.Fatal("changed after refusal")
				}
				if mode == "repeat-recover" {
					// Only recovery may claim the port. A check must work beside
					// another listener and leave it and the saved trial alone.
					ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
					if err != nil {
						t.Fatal(err)
					}
					defer ln.Close()
					files := savedFiles(t, base)
					reopen = "verify-recovery"
					refuse(strings.Repeat("0", 64))
					t.Run("blocked output", func(t *testing.T) {
						checkBlockedReceipt(t, direct, "verify-recovery", receipt)
					})
					for range 2 {
						c := recoverCmd(receipt)
						var diagnostic bytes.Buffer
						c.Stderr = &diagnostic
						out, err := c.Output()
						if err != nil || diagnostic.Len() != 0 || string(out) != "recovery receipt verified\n" {
							t.Fatal("verify recovery receipt", err)
						}
					}
					reopen = "recover"
					if !maps.Equal(files, savedFiles(t, base)) || p.current(f.root, base) != nil {
						t.Fatal("verification changed the saved trial")
					}
					if err := ln.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
						t.Fatal(err)
					}
					if conn, err := ln.Accept(); err == nil {
						conn.Close()
						t.Fatal("verification contacted the listener")
					} else if !errors.Is(err, os.ErrDeadlineExceeded) {
						t.Fatal(err)
					}
					if err := ln.Close(); err != nil {
						t.Fatal(err)
					}
					t.Log("verified the receipt twice beside another listener without changing the trial")
				}
				if cancelReceipt {
					source := filepath.Join(f.root, "compose.yaml")
					flipByte(t, source)
					refuseRecovery(receipt)
					flipByte(t, source)
					// Cancellation may change only the record and the proof. It
					// must leave another listener on the saved port alone.
					ln, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
					if err != nil {
						t.Fatal(err)
					}
					defer ln.Close()
					proofPath := filepath.Join(journal, "wake-proof")
					kept := func() map[string]string {
						t.Helper()
						files := savedFiles(t, base)
						for _, path := range []string{journal, filepath.Join(journal, "volume-00000001"), proofPath} {
							delete(files, path)
						}
						return files
					}
					files := kept()
					reopen = "cancel-recovery"
					refuse(strings.Repeat("0", 64))
					checkRecord(3, recovery.Sleeping)
					if got, err := os.ReadFile(proofPath); err != nil || !bytes.Equal(got, proof) {
						t.Fatal("refused cancellation changed the proof", err)
					}
					putBack := keepReceipt(t, proofPath)
					c := recoverCmd(receipt)
					var diagnostic bytes.Buffer
					c.Stderr = &diagnostic
					out, err := c.Output()
					if err != nil || diagnostic.Len() != 0 || string(out) != "recovery receipt cancelled\n" {
						t.Fatal("cancel recovery receipt", err)
					}
					reopen = "recover"
					refuseSpent := func() {
						t.Helper()
						refuseRecovery(receipt)
						// The lost owner had armed generation 4.
						checkRecord(4, recovery.Stopped)
						if !maps.Equal(files, kept()) || inspect() != saved || p.current(f.root, base) != nil {
							t.Fatal("cancellation changed the disk or preparation")
						}
					}
					requireNoProof := func() {
						t.Helper()
						if _, err := os.Lstat(proofPath); !os.IsNotExist(err) {
							t.Fatal("recovery proof survived cancellation", err)
						}
					}
					requireNoProof()
					refuseSpent()
					if err := ln.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
						t.Fatal(err)
					}
					if conn, err := ln.Accept(); err == nil {
						conn.Close()
						t.Fatal("cancellation or replay contacted the listener")
					} else if !errors.Is(err, os.ErrDeadlineExceeded) {
						t.Fatal(err)
					}
					if err := ln.Close(); err != nil {
						t.Fatal(err)
					}
					// A free port must not make the receipt work again, even
					// with the proof that a failed removal would leave.
					refuseSpent()
					requireNoProof()
					if err := os.WriteFile(proofPath, proof, 0600); err != nil {
						t.Fatal(err)
					}
					refuseSpent()
					if ports.Listening(port) {
						t.Fatal("replay opened the saved port")
					}
					t.Log("cancelled the receipt beside another listener, kept the detached disk and refused every replay")
					if mode == "repeat-cancel" {
						// A missing line must not undo the saved stop, and a missing
						// URL must not leave a usable receipt or a sleeping guest.
						for _, tc := range []struct {
							name  string
							check func(*testing.T)
						}{
							{"blocked output", func(t *testing.T) {
								checkBlockedReceipt(t, direct, "cancel-recovery", receipt)
							}},
							{"failed recover output", func(t *testing.T) {
								checkFailedReopen(t, direct, "recover", receipt, proofPath)
							}},
							{"blocked recover output", func(t *testing.T) {
								checkBlockedReopen(t, direct, "recover", receipt, proofPath)
							}},
						} {
							ran := false
							t.Run(tc.name, func(t *testing.T) {
								ran = true
								putBack(t)
								checkCycleRecord(t, journal, 3, recovery.Sleeping)
								tc.check(t)
							})
							// If -run leaves the case out, its receipt was not put
							// back and no new stop needs a check.
							if !ran {
								continue
							}
							checkReopenReleased(t, journal, port)
							requireNoProof()
							refuseSpent()
							requireNoProof()
						}
					}
					return
				}
				next = freshOwner(receipt, 3, "wake-proof", write, read, firstWake, active, again)
			}
		}
	}
	changedDisk := mode == "handoff-reads-renew-changed" || mode == "changed" || mode == "foreground-changed" || mode == "repeat-changed"
	if mode == "handoff-reads-renew-stop" || mode == "stop" || mode == "loss-stop" || warmStop || mode == "repeat-idle-stop" || mode == "repeat-stop" || changedDisk {
		if !changedDisk {
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
		} else {
			// Change a byte outside the ext4 superblock. The owner must
			// reject the image before the next mount, even if it boots.
			flipByte(t, disk)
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
			if renew {
				req.Header.Set("Stackfork-Read", fmt.Sprintf("next-%d", generation))
				req.Header.Set("Prefer", "stackfork-reads-v2")
			}
			if res, err := transport.RoundTrip(req); err == nil {
				res.Body.Close()
				t.Fatal("received response after disk changed")
			} else if !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
				t.Fatal("expected the wake connection to close without a response", err)
			}
		}
		if scanner.Scan() || scanner.Err() != nil {
			t.Fatal("unexpected output on abort", scanner.Err())
		}
		if err := cmd.Wait(); err == nil || cmd.ProcessState.ExitCode() != 1 || stderr.String() != failure {
			t.Fatal("expected cycle failure", err, stderr.String())
		}
		after := inspect()
		if warmStop && after == saved {
			t.Fatal("first wake did not advance the disk before stop")
		}
		if ports.Listening(port) || ports.Bound(port) || (!loss && !warmStop && after != saved) {
			t.Fatal("listener retained or disk modified after abort")
		}
		checkRecord(generation, recovery.Stopped)
		if changedDisk {
			t.Log("wake refused after guest disk change, owner stopped and port released")
		}
		return
	}
	finalRead := time.Now()
	if renew && !checkpoint {
		reads.preference = "stackfork-finish-v2"
		reads.read(ctx, t, fmt.Sprintf("next-%d", generation))
		if len(reads.seen) != 10 {
			t.Fatal("missing renewal replies")
		}
	} else {
		get(next, "final")
	}
	wakeAgain := time.Since(finalRead)
	if reads != nil && !renew {
		if !scanner.Scan() || scanner.Text() != "warm" || !scanner.Scan() || scanner.Text() != "sleeping" {
			t.Fatal("missing read events after final GET")
		}
		t.Log("HTTP selected all reads after URL publication")
	}
	if !scanner.Scan() || scanner.Text() != "stopped" || scanner.Scan() || scanner.Err() != nil {
		t.Fatal("missing clean stop", scanner.Err())
	}
	if err := cmd.Wait(); err != nil || stderr.Len() != 0 {
		t.Fatal("cycle exit", err, stderr.String())
	}
	if ports.Listening(port) || ports.Bound(port) || p.current(f.root, base) != nil {
		t.Fatal("listener or preparation after exit")
	}
	checkRecord(generation, recovery.Stopped)
	if recoverable || checkpoint {
		refuseRecovery(receipt)
		reopen = "verify-checkpoint"
		refuse(receipt)
	}
	if checkpoint {
		reopen = "cancel-checkpoint"
		refuse(receipt)
		checkSpentCheckpoint(generation)
	}
	final := inspect()
	if !loss && final == saved {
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
	want := recovery.Record{Key: recovery.Key{Project: [32]byte{1}, Volume: 1}, Generation: generation, Phase: recovery.Stopped}
	if got, err := store.Load(want.Key); err != nil || got != want {
		t.Fatal("cycle journal", got, err)
	}
	if checkpoint {
		t.Log("three sessions, detached checkpoint, original value on a fresh URL and terminal stop")
	} else if renew {
		t.Log("three sessions and an explicit final read on the same URL")
	} else if reads != nil {
		t.Logf("one read URL, client GET first wake %s, warm %s, second wake %s", cold, warm, wakeAgain)
	} else if recoverable {
		t.Log("reclaimed the original port and read the saved value after owner loss")
	} else if skipWarm {
		t.Log("second wake returned the original value without a warm read")
	} else if repeat {
		t.Logf("client GET first wake %s, warm %s, second wake %s", cold, warm, wakeAgain)
	} else if loss {
		t.Log("confirmed saved API value after explicit launcher loss, replacement and final stop")
	} else {
		t.Log("confirmed saved API value after idle, demand wake and final stop")
	}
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
	o := probeOwner{store: store, disk: &cycleDisk{}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// A cancelled replacement must also give up the interrupted Ready
	// record when it cannot reserve the next generation.
	if err := o.replace(ctx, first, "", nil); err == nil {
		t.Fatal("accepted interrupted replacement")
	}
	stopped = ready
	stopped.Phase = recovery.Stopped
	if got, err := store.Load(first.Key); err != nil || got != stopped {
		t.Fatal("abandoned replacement", got, err)
	}
	first, err = store.Update(stopped, recovery.Starting)
	if err != nil {
		t.Fatal(err)
	}
	ready, err = store.Update(first, recovery.Ready)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.Update(ready, recovery.Sleeping); err != nil {
		t.Fatal(err)
	}
	if err := o.resume(ctx, first, ""); err == nil {
		t.Fatal("accepted interrupted disk check")
	}
	want := first
	want.Phase = recovery.Stopped
	if got, err := store.Load(first.Key); err != nil || got != want {
		t.Fatal("abandoned sleep", got, err)
	}
}

// Use a real linkable file so a missing admission check would succeed.
func checkCyclePhases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk")
	if err := os.WriteFile(path, []byte("sample"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := recovery.InspectDisk(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		phase      string
		repeat     bool
		generation uint64
	}{
		{probe.CycleCreate, false, 2}, {probe.CycleCreate, true, 2},
		{probe.CycleRead, false, 3}, {probe.CycleRead, true, 0},
		{probe.CycleWarm, false, 0}, {probe.CycleWarm, true, 3},
		{probe.CycleAgain, false, 0}, {probe.CycleAgain, true, 4},
		{probe.CycleContinue, false, 0}, {probe.CycleContinue, true, 5},
	} {
		d := cycleDisk{path: path, file: file, expected: pin, phase: tc.phase, repeat: tc.repeat}
		if d.phase == probe.CycleContinue {
			d.next = 5
		}
		for n := uint64(1); n <= 6; n++ {
			dir := t.TempDir()
			start := recovery.Record{Key: recovery.Key{Project: [32]byte{1}, Volume: 1}, Generation: n, Phase: recovery.Starting}
			err := d.attach(t.Context(), dir, start)
			link := filepath.Join(dir, "volume.img")
			if n == tc.generation {
				if err != nil {
					t.Fatal(tc, n, err)
				}
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
			} else if _, statErr := os.Lstat(link); !errors.Is(err, recovery.ErrInvalid) || !os.IsNotExist(statErr) {
				t.Fatal("expected refusal before linking", tc, n, err, statErr)
			}
		}
	}
}

// Hold a claim across the deadline without scheduling a network race.
// A claimed URL must deliver its result, even when dispatch has not begun.
func checkWarmAdmission(t *testing.T) {
	for _, mode := range []string{"unused", "claimed", "failed", "stopped", "required"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := probeReads{results: make(chan error, 1)}
				done := make(chan struct{})
				type result struct {
					idle bool
					err  error
				}
				reply := make(chan result, 1)
				go func() {
					idle, err := r.awaitReply(t.Context(), done, mode != "required")
					reply <- result{idle, err}
				}()
				synctest.Wait()
				time.Sleep(time.Second - time.Nanosecond)
				synctest.Wait()
				if len(reply) != 0 || r.used[1].Load() {
					t.Fatal("early expiry")
				}
				if mode == "claimed" || mode == "failed" || mode == "stopped" {
					if !r.used[1].CompareAndSwap(false, true) {
						t.Fatal("claim refused")
					}
				}
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				if mode == "unused" {
					if len(reply) != 1 || <-reply != (result{idle: true}) || r.used[1].CompareAndSwap(false, true) {
						t.Fatal("unused URL survived the deadline")
					}
					return
				}
				if len(reply) != 0 {
					t.Fatal("abandoned required or active read")
				}
				var want error
				if mode == "stopped" {
					want = context.Canceled
					close(done)
				} else {
					if mode == "required" && !r.used[1].CompareAndSwap(false, true) {
						t.Fatal("required URL expired")
					}
					if mode == "failed" {
						want = io.ErrUnexpectedEOF
					}
					r.results <- want
				}
				if got := <-reply; got.idle || got.err != want {
					t.Fatal("lost read result", got)
				}
			})
		})
	}
}
