//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"context"
	"errors"
	"io"
	"maps"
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

const (
	// The CLI interrupts its recovery helper after 150 seconds and kills it
	// eight seconds later. Leave it time to do that and remove its private copy.
	recoveryLimit = 170 * time.Second

	// Old connections can hold the saved port for up to 90 seconds. The rest
	// is for the checks before and after that wait.
	recoveryURLLimit = 2 * time.Minute

	recoveryProof = "wake-proof"
)

// TestStandaloneRecoveryCLI loses the owner of a sleeping guest and reads the
// saved value through the ordinary CLI. It needs the guest inputs, but no
// Docker client or daemon. The first owner is the helper itself, because the
// death of a CLI does not end its helper.
func TestStandaloneRecoveryCLI(t *testing.T) {
	inputs, formatter := os.Getenv("STACKFORK_VM_INPUTS"), os.Getenv("STACKFORK_VM_MKE2FS")
	if !filepath.IsAbs(inputs) || !filepath.IsAbs(formatter) {
		t.Fatal("set STACKFORK_VM_INPUTS and STACKFORK_VM_MKE2FS to absolute paths")
	}
	h := newIdleTrial(t, inputs, formatter)
	before := treeDigest(t, h.root)
	h.prepare(t)
	t.Log("prepared and checked a disposable guest state")

	// Any doubt from here on ends the test. The cleanup then keeps the state.
	h.use = idleStarted
	owner, out := h.launch(t, statusHandoffLimit, "", filepath.Join(h.bundle, probeCommand),
		"repeat", "-auto-idle", "-recoverable", "-boot-inputs", h.kernel, h.root, h.base)
	value, first, replied := h.writeAndWake(t, out)

	// Nobody visits the warm URL. The receipt comes before the last wake URL.
	h.next(t, out)
	stale := h.tokens
	code := readReceipt(t, out)
	last := h.next(t, out)
	if time.Since(replied) < time.Second {
		t.Fatal("the guest did not wait for a quiet second before the second sleep")
	}
	saved := h.asleep(t, 3, last, stale...)
	if saved == first {
		t.Fatal("the first wake did not update the disk")
	}
	proof, err := boundedFile(filepath.Join(h.journal, recoveryProof), true, 64)
	if err != nil || string(proof) != digest([]byte(value)) {
		t.Fatal("the saved proof does not match the original value")
	}
	t.Log("the second idle shutdown detached the disk and issued a receipt")
	h.recoverOnce(t, owner, out, code, value, saved)
	if h.prepared.current(h.root, h.base) != nil || treeDigest(t, h.root) != before {
		t.Fatal("the checkout or its preparation changed")
	}
}

// recoverOnce loses a guest that sleeps with this unused receipt. It then
// verifies the receipt, recovers once on a new URL and requires that both
// commands refuse the used code. Every earlier URL must stay refused.
func (h *idleTrial) recoverOnce(t *testing.T, owner *serveProcess, out *os.File, code, value string, saved recovery.Disk) {
	t.Helper()
	files := savedFiles(t, h.base)
	h.lose(t, owner)
	checkRest(t, out, "")
	h.settled(t, 3, recovery.Sleeping, files)
	t.Log("the sleeping helper died, released the journal and its port and left the files unchanged")

	wrong := "0" + code[1:]
	if wrong == code {
		wrong = "1" + code[1:]
	}
	h.refuse(t, wrong)
	h.settled(t, 3, recovery.Sleeping, files)
	t.Log("the CLI refused a wrong code and changed nothing")

	h.entry = code + "\n"
	p, r := h.guest(t, "--guest-recover", "verify")
	h.succeeded(t, p)
	checkRest(t, r, "recovery receipt verified\n")
	h.settled(t, 3, recovery.Sleeping, files)
	t.Log("the CLI verified the receipt and changed nothing")

	stale := h.tokens
	p, r = h.launch(t, recoveryLimit, h.entry, h.cli,
		"doctor", "--guest-recover", h.root, h.base, h.bundle, h.pin, h.kernel)
	fresh := h.nextWithin(t, r, recoveryURLLimit)
	h.spent(t)
	if h.asleep(t, 3, fresh, stale...) != saved {
		t.Fatal("the recovery changed the disk before its read")
	}
	h.request(t, "GET", fresh, idleReply("200 OK", "api:"+fresh+":"+value))
	t.Log("the CLI recovered on the saved port and returned the original value on a new URL")
	h.stopped(t, p, r)
	// An accepted replay could start another guest. Until both commands have
	// refused, the cleanup must not rely on the stop above.
	h.use = idleStarted
	h.spent(t)
	t.Log("the CLI stopped the guest, released the journal and closed its port")

	files = savedFiles(t, h.base)
	h.refuse(t, code)
	h.settled(t, 4, recovery.Stopped, files)
	h.use = idleStopped
	t.Log("the CLI refused the used receipt and changed nothing")
}

// launch starts one process like launchTo and returns the only reader of its
// stdout.
func (h *idleTrial) launch(t *testing.T, limit time.Duration, stdin, name string, args ...string) (*serveProcess, *os.File) {
	t.Helper()
	r, w := servePipe(t)
	p := h.launchTo(t, w, nil, limit, stdin, name, args...)
	if w.Close() != nil {
		t.Fatal("cannot close the output of the process")
	}
	return p, r
}

// launchTo starts one process with an empty environment. At the limit, or if the
// test ends early, the process gets SIGTERM through its own handle and time to
// stop its guest. Never force it, because a guest could still use the disk. The
// helper and the CLI both have a time limit of their own. If the process can
// block on a full stdout, the cleanup calls drain before it sends the signal.
func (h *idleTrial) launchTo(t *testing.T, stdout *os.File, drain func(), limit time.Duration, stdin, name string, args ...string) *serveProcess {
	t.Helper()
	// The context of the test ends before its cleanup, so a signal from it could
	// come before the drain. Do not use that context.
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	p := &serveProcess{done: make(chan struct{})}
	p.cmd = exec.CommandContext(ctx, name, args...)
	p.cmd.Dir, p.cmd.Env = h.work, []string{}
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = strings.NewReader(stdin), stdout, &p.stderr
	// Without a WaitDelay, Wait never sends SIGKILL.
	p.cmd.Cancel = func() error { return p.cmd.Process.Signal(syscall.SIGTERM) }
	if p.cmd.Start() != nil {
		cancel()
		t.Fatal("the process did not start")
	}
	go func() {
		defer close(p.done)
		p.err = p.cmd.Wait()
	}()
	t.Cleanup(func() {
		if drain != nil {
			drain()
		}
		cancel()
		select {
		case <-p.done:
		case <-time.After(statusHandoffStop):
			h.keepState = true
			t.Error("left a process that did not stop, " + idleLeftovers)
		}
	})
	return p
}

// readReceipt reads one receipt line and returns its code. It takes only the
// bytes of that line, because the wake URL can come at once.
func readReceipt(t *testing.T, r *os.File) string {
	t.Helper()
	if r.SetReadDeadline(time.Now().Add(idleURLLimit)) != nil {
		t.Fatal("cannot limit the wait for the receipt")
	}
	line := make([]byte, len("receipt ")+64+len("\n"))
	if n, err := io.ReadFull(r, line); err != nil {
		t.Fatal("the helper printed no receipt", n)
	}
	code, ok := strings.CutPrefix(string(line), "receipt ")
	code, ended := strings.CutSuffix(code, "\n")
	if !ok || !ended || strings.Trim(code, "0123456789abcdef") != "" {
		t.Fatal("unexpected receipt line")
	}
	return code
}

// lose kills the sleeping helper that this test started and reaps it. Call it
// only after asleep, when the guest has exited and the disk is detached.
func (h *idleTrial) lose(t *testing.T, p *serveProcess) {
	t.Helper()
	// The helper must still own the journal, or the loss would prove nothing.
	store, err := recovery.OpenCommitted(h.journal)
	if err == nil {
		store.Close()
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal("the sleeping helper does not hold the journal")
	}
	// Kill fails if the helper has already exited.
	if p.cmd.Process.Kill() != nil {
		t.Fatal("cannot kill the sleeping helper")
	}
	select {
	case <-p.done:
	case <-time.After(statusHandoffStop):
		t.Fatal("the killed helper did not exit")
	}
	status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL || p.stderr.Len() != 0 {
		t.Fatal("the helper ended before the kill", p.stderr.Len())
	}
}

// settled requires a closed port, an unlocked journal with this record and the
// same files. It compares contents, modification times and metadata change times.
func (h *idleTrial) settled(t *testing.T, generation uint64, phase recovery.Phase, files map[string]string) {
	t.Helper()
	if ports.Listening(h.port) {
		t.Fatal("guest port open without an owner")
	}
	checkIdleRecord(t, h.journal, generation, phase)
	if !maps.Equal(files, savedFiles(t, h.base)) {
		t.Fatal("the saved guest files changed")
	}
}

// refuse sends the code to a check and to a recovery. Each one must print only
// its fixed message and exit with status 1.
func (h *idleTrial) refuse(t *testing.T, code string) {
	t.Helper()
	h.entry = code + "\n"
	for _, c := range []struct {
		flags   []string
		message string
	}{
		{[]string{"verify"}, "stackfork: guest API recovery receipt not verified\n"},
		{nil, "stackfork: guest API recovery failed\n"},
	} {
		p, r := h.guest(t, "--guest-recover", c.flags...)
		select {
		case <-p.done:
		case <-time.After(30 * time.Second):
			t.Fatal("the CLI did not refuse the receipt in time")
		}
		if p.cmd.ProcessState.ExitCode() != 1 || p.stderr.String() != c.message {
			t.Fatal("unexpected result for a refused receipt", p.cmd.ProcessState.ExitCode(), p.stderr.Len())
		}
		checkRest(t, r, "")
	}
}

// spent requires that the recovery removed its proof.
func (h *idleTrial) spent(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(h.journal, recoveryProof)); !os.IsNotExist(err) {
		t.Fatal("cannot confirm that the recovery used up its proof")
	}
}
