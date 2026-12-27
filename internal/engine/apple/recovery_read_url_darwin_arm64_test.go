//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// receiptPipes are the lines of the shared URL trial that only the receipt
// adds or can change. sharedURLPipes covers the first URL and the warm event.
// Each case stores its own proof in proof while the guest sleeps.
func receiptPipes(proof **os.File) []fullPipe {
	return []fullPipe{
		{
			name: "receipt", generation: 3, limit: restOutputLimit,
			block: func(t *testing.T, h *idleTrial) *idleOutput {
				o := h.holdReceipt(t)
				value, shared, _ := h.writeAndSleep(t, o.r)
				h.reader(shared, value).read(t.Context(), t, "first")
				h.event(t, o.r, "warm")
				o.fill(t)
				h.await(t, o, idleURLLimit, 3, recovery.Sleeping, "the guest did not sleep again")
				*proof = h.awaitProof(t, o, value)
				return o
			},
		},
		{
			name: "last line", generation: 4, limit: restOutputLimit, last: true,
			block: func(t *testing.T, h *idleTrial) *idleOutput {
				o := h.holdReceipt(t)
				value, shared, _ := h.writeAndSleep(t, o.r)
				reads := h.reader(shared, value)
				reads.read(t.Context(), t, "first")
				h.event(t, o.r, "warm")
				readReceipt(t, o.r)
				h.event(t, o.r, "sleeping")
				*proof = h.ownProof(t, value)
				o.fill(t)
				reads.read(t.Context(), t, "final")
				h.await(t, o, idleURLLimit, 4, recovery.Stopped, "the last read saved no stop")
				return o
			},
		},
	}
}

// TestStandaloneRecoveryReadURLCLI reads one value on the same private URL
// after each of two automatic shutdowns, with a receipt at the second one. On
// another preparation it loses the sleeping helper and recovers that value once
// on a new URL. It needs the guest inputs, but no Docker client or daemon.
func TestStandaloneRecoveryReadURLCLI(t *testing.T) {
	// These two need no guest. Start none if its cleanup could remove evidence.
	if !t.Run("proof cleanup", testProofCleanup) || !t.Run("drain before signal", testDrainOrder) {
		t.FailNow()
	}
	inputs, formatter := os.Getenv("STACKFORK_VM_INPUTS"), os.Getenv("STACKFORK_VM_MKE2FS")
	if !filepath.IsAbs(inputs) || !filepath.IsAbs(formatter) {
		t.Fatal("set STACKFORK_VM_INPUTS and STACKFORK_VM_MKE2FS to absolute paths")
	}
	h := newIdleTrial(t, inputs, formatter)
	before := treeDigest(t, h.root)
	var proof *os.File
	for _, c := range receiptPipes(&proof) {
		h.onFreshState(t, "full pipe at "+c.name, func(t *testing.T, trial *idleTrial) {
			trial.checkFullPipe(t, c)
			if err := trial.removeEmptyProof(proof); err != nil {
				t.Fatal(err)
			}
		})
	}
	h.onFreshState(t, "normal stop", func(t *testing.T, trial *idleTrial) {
		p, r := trial.guest(t, "--guest-recoverable", "--read-url")
		reads, code, _, proof := trial.sleepWithReceipt(t, r)
		reads.read(t.Context(), t, "final")
		t.Log("the second wake returned the original value on the same URL")
		trial.stopped(t, p, r)
		t.Log("the CLI stopped the guest, released the journal and closed its port")

		// An accepted replay could start another guest. Until both commands have
		// refused, the cleanup must not rely on the stop above.
		trial.use = idleStarted
		files := savedFiles(t, trial.base)
		trial.refuse(t, code)
		trial.settled(t, 4, recovery.Stopped, files)
		trial.use = idleStopped
		t.Log("the CLI refused the unused receipt of a stopped trial and changed nothing")
		// This also requires an unchanged preparation.
		if err := trial.removeEmptyProof(proof); err != nil {
			t.Fatal(err)
		}
	})

	// The first owner is the helper itself, because the death of a CLI does not
	// end its helper.
	h.prepare(t)
	// Any doubt from here on ends the test. The cleanup then keeps the state.
	h.use = idleStarted
	owner, out := h.launch(t, statusHandoffLimit, "", filepath.Join(h.bundle, probeCommand),
		"repeat", "-auto-idle", "-read-url", "-recoverable", "-boot-inputs", h.kernel, h.root, h.base)
	reads, code, saved, _ := h.sleepWithReceipt(t, out)
	// This also requires a new URL and a 404 on the shared one.
	h.recoverOnce(t, owner, out, code, reads.value, saved)
	if h.prepared.current(h.root, h.base) != nil || treeDigest(t, h.root) != before {
		t.Fatal("the checkout or its preparation changed")
	}
}

// onFreshState runs one case on its own preparation of this checkout. Call it
// before the trial of h, because only one preparation may exist at a time. Once
// the guest has started, only a run without any failure may remove the state.
func (h *idleTrial) onFreshState(t *testing.T, name string, run func(*testing.T, *idleTrial)) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		trial := &idleTrial{statusHandoff: statusHandoff{
			serveHelper: serveHelper{
				statusTrial: statusTrial{root: h.root, project: h.project},
				work:        h.work, bundle: h.bundle, kernel: h.kernel,
			},
			cli: h.cli, pin: h.pin,
		}}
		if len(trial.states(t)) != 0 {
			t.Fatal("an earlier case left its guest state")
		}
		finished := false
		t.Cleanup(func() {
			if err := trial.discardFinished(trial.states(t), finished); err != nil {
				t.Error(err)
			}
		})
		trial.prepare(t)
		trial.use = idleStarted
		run(t, trial)
		finished = !t.Failed()
	})
	if len(h.states(t)) != 0 {
		// It is not the state of h, so h must not remove it either.
		h.keepState = true
		t.Fatal("a case kept its guest state, " + idleLeftovers)
	}
}

// discardFinished is discard for a trial that must also account for its proof.
// After a confirmed stop, discard alone would accept a state whose proof is
// missing. So a started trial that did not finish always keeps its state.
func (h *idleTrial) discardFinished(states []string, finished bool) error {
	if h.use != idleUnused && !finished {
		h.keepState = true
	}
	return h.discard(states)
}

// sleepWithReceipt writes the value of a new trial, reads it once on the shared
// URL and lets the guest sleep twice. It returns with the last read on offer.
// The value is in reads, and proof is the file that ownProof returns.
func (h *idleTrial) sleepWithReceipt(t *testing.T, r *os.File) (reads *trialReader, code string, saved recovery.Disk, proof *os.File) {
	t.Helper()
	value, shared, first := h.writeAndSleep(t, r)
	write, read := h.tokens[0], h.tokens[1]
	reads = h.reader(shared, value)
	h.offered(t, reads, 2, "first", first, "warm", "final")
	h.readUnrenewed(t, reads)
	replied := time.Now()
	h.event(t, r, "warm")
	reads.wait(t.Context(), t, "warm")
	t.Log("HEAD did not wake the guest, and the first wake returned the original value without a renewal")

	// Nobody takes the warm read. The receipt comes before the last offer.
	code = readReceipt(t, r)
	h.event(t, r, "sleeping")
	if time.Since(replied) < time.Second {
		t.Fatal("the guest did not wait for a quiet second before the second sleep")
	}
	saved = h.asleep(t, 3, shared, write, read)
	if saved == first {
		t.Fatal("the first wake did not update the disk")
	}
	proof = h.ownProof(t, value)
	h.offered(t, reads, 3, "final", saved, "first", "warm")
	t.Log("the guest slept without a warm read, issued a receipt and offered the last wake on the same URL")
	return reads, code, saved, proof
}

// readUnrenewed takes the first read and asks for a renewable session. A trial
// with a receipt must answer it as an ordinary read and acknowledge nothing.
func (h *idleTrial) readUnrenewed(t *testing.T, reads *trialReader) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	reads.preference = continuationPreference
	res, err := reads.request(ctx, t, "GET", "", "first")
	reads.preference = ""
	if err != nil {
		t.Fatal("the first read got no reply")
	}
	data := readTrialBody(t, res)
	if res.StatusCode != 200 || res.Header.Get("Stackfork-Read") != "first" || len(res.Header.Values("Preference-Applied")) != 0 {
		t.Fatal("unexpected reply to a renewal request", res.StatusCode)
	}
	parts := strings.Split(string(data), ":")
	if len(parts) != 3 || parts[0] != "api" || len(parts[1]) != 32 || parts[2] != reads.value || reads.seen[parts[1]] {
		t.Fatal("wrong value or repeated challenge in the first read", len(data))
	}
	reads.seen[parts[1]] = true
}

// ownProof returns the open proof of this value. Call it while the guest sleeps
// with a receipt. The open file keeps its inode in use until the test ends, so
// that no later file can pass for it.
func (h *idleTrial) ownProof(t *testing.T, value string) *os.File {
	t.Helper()
	proof := h.openProof(value)
	if proof == nil {
		t.Fatal("the saved proof does not match the original value")
	}
	t.Cleanup(func() { proof.Close() })
	return proof
}

// awaitProof is ownProof for a helper that cannot print its receipt. The proof
// appears a little after the saved sleep. The helper empties it before it saves
// the stop, so a full proof also shows that the guest still sleeps.
func (h *idleTrial) awaitProof(t *testing.T, o *idleOutput, value string) *os.File {
	t.Helper()
	for until := time.Now().Add(restOutputLimit); ; {
		if proof := h.openProof(value); proof != nil {
			t.Cleanup(func() { proof.Close() })
			return proof
		}
		if time.Now().After(until) || o.exited(10*time.Millisecond) {
			h.abandon(t, o, "the helper saved no proof before it gave up the receipt")
		}
	}
}

// openProof returns nil unless the journal has a complete, private proof of
// this value.
func (h *idleTrial) openProof(value string) *os.File {
	proof, err := openBounded(filepath.Join(h.journal, recoveryProof), true, 64)
	if err != nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(proof, 65))
	if err != nil || string(data) != digest([]byte(value)) || !h.holdsProof(proof, 64) {
		proof.Close()
		return nil
	}
	return proof
}

// holdsProof requires that the journal still has this same file as its proof,
// with this size, private and without another link.
func (h *idleTrial) holdsProof(proof *os.File, size int64) bool {
	info, err := os.Lstat(filepath.Join(h.journal, recoveryProof))
	if err != nil {
		return false
	}
	own, err := proof.Stat()
	if err != nil || !os.SameFile(own, info) {
		return false
	}
	stat := info.Sys().(*syscall.Stat_t)
	return info.Mode() == 0600 && info.Size() == size && stat.Nlink == 1 && stat.Uid == uint32(os.Geteuid())
}

// removeEmptyProof removes the proof that a controlled stop has emptied. It
// takes the file from ownProof or awaitProof. The cleanup accepts only the
// record and the disk in the journal, so check everything that it would remove
// first. After a refusal all files must stay as evidence. The errors never
// include a path.
func (h *idleTrial) removeEmptyProof(proof *os.File) error {
	if h.use != idleStopped || proof == nil {
		return errors.New("no confirmed stop or no proof from the sleeping guest")
	}
	info, err := os.Lstat(h.base)
	if err != nil || !os.SameFile(info, h.stateDir) || h.prepared.current(h.root, h.base) != nil {
		return errors.New("the guest state no longer matches its preparation")
	}
	if !holdsOnly(h.base, h.project) ||
		!holdsOnly(filepath.Join(h.base, h.project), "compose.json", idleJournal, "manifest.json") ||
		!holdsOnly(h.journal, idleRecord, idleDisk, recoveryProof) {
		return errors.New("a stopped trial has missing, unexpected or unreadable files")
	}
	if !h.holdsProof(proof, 0) {
		return errors.New("a stopped trial did not empty its own proof")
	}
	if os.Remove(filepath.Join(h.journal, recoveryProof)) != nil {
		return errors.New("cannot remove the empty proof")
	}
	return nil
}

// holdReceipt is hold for a trial with a receipt.
func (h *idleTrial) holdReceipt(t *testing.T) *idleOutput {
	t.Helper()
	copies, err := os.MkdirTemp(h.work, "journal-")
	if err != nil {
		t.Fatal("cannot create a directory for the copied record")
	}
	r, w := servePipe(t)
	if syscall.SetNonblock(int(w.Fd()), false) != nil {
		t.Fatal("cannot make the output of the CLI block")
	}
	o := &idleOutput{r: r, w: w, copies: copies}
	o.drain = sync.OnceFunc(func() {
		_ = r.SetReadDeadline(time.Time{})
		go func() { _, _ = io.Copy(io.Discard, r) }()
	})
	// The drain comes before any signal of the cleanup, so that a blocked helper
	// can go on and stop its guest before the CLI would kill it.
	o.p = h.launchTo(t, w, o.drain, statusHandoffLimit, "", h.cli,
		"doctor", "--guest-recoverable", "--read-url", h.root, h.base, h.bundle, h.pin, h.kernel)
	return o
}

// testProofCleanup needs no Docker, VM, CLI or guest inputs. All its files are
// synthetic and stay in the test's own temporary directories.
func testProofCleanup(t *testing.T) {
	source, err := os.ReadFile("../composeplan/testdata/compose.yaml")
	if err != nil || digest(source) != checkoutPin {
		t.Fatal("unexpected API source")
	}
	root := filepath.Join(physicalTemp(t), "checkout")
	if os.MkdirAll(filepath.Join(root, ".git"), 0700) != nil {
		t.Fatal("cannot create the synthetic checkout")
	}
	writeTrialFile(t, filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"))
	writeTrialFile(t, filepath.Join(root, "compose.yaml"), source)

	const value = "synthetic value"
	// asleep returns a synthetic state with a complete proof of the value.
	asleep := func(t *testing.T) (h *idleTrial, path string) {
		t.Helper()
		h = newIdleState(t, root)
		h.use, h.journal = idleStarted, filepath.Join(h.base, h.project, idleJournal)
		if os.Mkdir(h.journal, 0700) != nil {
			t.Fatal("cannot create the synthetic journal")
		}
		writeTrialFile(t, filepath.Join(h.journal, idleRecord), []byte("synthetic record"))
		writeTrialFile(t, filepath.Join(h.journal, idleDisk), []byte("synthetic disk"))
		path = filepath.Join(h.journal, recoveryProof)
		writeTrialFile(t, path, []byte(digest([]byte(value))))
		return h, path
	}

	// Each change happens after the stop has emptied the proof in place.
	for _, c := range []struct {
		name    string
		change  func(h *idleTrial, path string) error
		unseen  bool // the test did not see the proof while the guest slept
		removed bool
	}{
		{name: "own empty proof", removed: true},
		{name: "proof not seen", unseen: true},
		{name: "missing proof", change: func(_ *idleTrial, path string) error { return os.Remove(path) }},
		{name: "replaced proof", change: func(_ *idleTrial, path string) error {
			return errors.Join(os.Remove(path), os.WriteFile(path, nil, 0600))
		}},
		{name: "proof behind a link", change: func(h *idleTrial, path string) error {
			moved := filepath.Join(filepath.Dir(h.base), "moved")
			return errors.Join(os.Rename(path, moved), os.Symlink(moved, path))
		}},
		{name: "proof with a second link", change: func(h *idleTrial, path string) error {
			return os.Link(path, filepath.Join(filepath.Dir(h.base), "second"))
		}},
		{name: "proof not emptied", change: func(_ *idleTrial, path string) error {
			return os.WriteFile(path, []byte(digest([]byte(value))), 0600)
		}},
		{name: "proof with another mode", change: func(_ *idleTrial, path string) error { return os.Chmod(path, 0640) }},
		{name: "unrelated journal file", change: func(h *idleTrial, _ string) error {
			return os.WriteFile(filepath.Join(h.journal, "notes"), []byte("unrelated"), 0600)
		}},
		{name: "missing disk", change: func(h *idleTrial, _ string) error { return os.Remove(filepath.Join(h.journal, idleDisk)) }},
		{name: "unrelated project file", change: func(h *idleTrial, _ string) error {
			return os.WriteFile(filepath.Join(h.base, h.project, "notes"), []byte("unrelated"), 0600)
		}},
		{name: "unrelated state file", change: func(h *idleTrial, _ string) error {
			return os.WriteFile(filepath.Join(h.base, "notes"), []byte("unrelated"), 0600)
		}},
		{name: "other preparation", change: func(h *idleTrial, _ string) error {
			h.prepared.manifestHash = digest(nil)
			return nil
		}},
		{name: "other state directory", change: func(h *idleTrial, _ string) (err error) {
			h.stateDir, err = os.Lstat(root)
			return err
		}},
		{name: "no confirmed stop", change: func(h *idleTrial, _ string) error {
			h.use = idleStarted
			return nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, path := asleep(t)
			proof := h.ownProof(t, value)
			if c.unseen {
				proof = nil
			}
			if os.Truncate(path, 0) != nil {
				t.Fatal("cannot empty the synthetic proof")
			}
			h.use = idleStopped
			if c.change != nil && c.change(h, path) != nil {
				t.Fatal("cannot change the synthetic state")
			}
			files := savedFiles(t, h.base)
			err := h.removeEmptyProof(proof)
			if c.removed {
				if err != nil {
					t.Fatal("refused the proof of this trial:", err)
				}
				err = h.discardFinished([]string{h.base}, true)
				if _, gone := os.Lstat(h.base); err != nil || !os.IsNotExist(gone) {
					t.Fatal("did not remove the expected files", err)
				}
				return
			}
			// The refusal ends a real case, and then its cleanup runs.
			for _, err := range []error{err, h.discardFinished([]string{h.base}, false)} {
				if err == nil || strings.Contains(err.Error(), h.base) {
					t.Fatal("expected a refusal without the private path")
				}
			}
			if !maps.Equal(files, savedFiles(t, h.base)) {
				t.Fatal("a refusal changed guest state that must stay")
			}
		})
	}

	t.Run("unrecognized proof", func(t *testing.T) {
		h, path := asleep(t)
		if h.openProof("other value") != nil {
			t.Fatal("accepted the proof of another value")
		}
		second := filepath.Join(filepath.Dir(h.base), "second")
		if os.Link(path, second) != nil {
			t.Fatal("cannot link the synthetic proof")
		}
		if h.openProof(value) != nil {
			t.Fatal("accepted a proof with a second link")
		}
		if os.Remove(second) != nil || os.Truncate(path, 63) != nil {
			t.Fatal("cannot shorten the synthetic proof")
		}
		if h.openProof(value) != nil {
			t.Fatal("accepted an incomplete proof")
		}
		if os.Remove(path) != nil {
			t.Fatal("cannot remove the synthetic proof")
		}
		if h.openProof(value) != nil {
			t.Fatal("accepted a missing proof")
		}
	})
}

// testDrainOrder lets a case end with a running process. The context of that
// case ends before its cleanup, but the signal must wait for the drain. The
// process stands in for the CLI and ends at the first SIGTERM.
func testDrainOrder(t *testing.T) {
	h := &idleTrial{}
	h.work = physicalTemp(t)
	_, w := servePipe(t)
	var p *serveProcess
	running := false
	t.Run("early end", func(t *testing.T) {
		p = h.launchTo(t, w, func() {
			select {
			case <-p.done:
			case <-time.After(200 * time.Millisecond):
				running = true
			}
		}, time.Minute, "", "/bin/sleep", "30")
	})
	if !running || h.keepState {
		t.Fatal("the process got no drain before its signal, or did not stop")
	}
	status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Fatal("the cleanup did not interrupt the process")
	}
}
