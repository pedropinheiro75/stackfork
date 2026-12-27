//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// TestStandaloneIdleReadURLCLI writes one value through the ordinary CLI's idle
// trial and reads it after each of two automatic shutdowns on the same private
// URL. It needs the guest inputs, but no Docker client or daemon.
func TestStandaloneIdleReadURLCLI(t *testing.T) {
	inputs, formatter := os.Getenv("STACKFORK_VM_INPUTS"), os.Getenv("STACKFORK_VM_MKE2FS")
	if !filepath.IsAbs(inputs) || !filepath.IsAbs(formatter) {
		t.Fatal("set STACKFORK_VM_INPUTS and STACKFORK_VM_MKE2FS to absolute paths")
	}
	h := newIdleTrial(t, inputs, formatter)
	before := treeDigest(t, h.root)
	h.checkFullPipes(t, sharedURLPipes)
	h.prepare(t)
	for _, args := range [][]string{
		{"repeat", "-read-url"},
		{"repeat", "-read-url", "-recoverable"},
		{"repeat", "-auto-idle", "-read-url", "-recoverable", "-checkpoint-after", "2"},
		{"cycle", "-read-url"},
	} {
		h.refuseFlags(t, args...)
	}
	t.Log("prepared a disposable guest state, and the helper refused other uses of a read URL")

	// Any doubt from here on ends the test. The cleanup then keeps the state.
	h.use = idleStarted
	p, r := h.guest(t, "--guest-idle", "--read-url")
	value, shared, first := h.writeAndSleep(t, r)
	write, read := h.tokens[0], h.tokens[1]
	reads := h.reader(shared, value)
	h.offered(t, reads, 2, "first", first, "warm", "final")
	reads.read(t.Context(), t, "first")
	replied := time.Now()
	h.event(t, r, "warm")
	reads.wait(t.Context(), t, "warm")
	t.Log("HEAD did not wake the guest, and the first wake returned the original value")

	// Nobody takes the warm read, so the guest must sleep on its own.
	h.event(t, r, "sleeping")
	if time.Since(replied) < time.Second {
		t.Fatal("the guest did not wait for a quiet second before the second sleep")
	}
	second := h.asleep(t, 3, shared, write, read)
	if second == first {
		t.Fatal("the first wake did not update the disk")
	}
	h.offered(t, reads, 3, "final", second, "first", "warm")
	t.Log("the guest slept without a warm read, and a late request for it left the last wake available")
	reads.read(t.Context(), t, "final")
	t.Log("the second wake returned the original value on the same URL")

	h.stopped(t, p, r)
	t.Log("the CLI stopped the guest, released the journal and closed its port")
	if h.prepared.current(h.root, h.base) != nil || treeDigest(t, h.root) != before {
		t.Fatal("the checkout or its preparation changed")
	}
}

// reader reads this value on the shared URL. Call it after writeAndSleep.
func (h *idleTrial) reader(shared, value string) *trialReader {
	return &trialReader{
		url:   fmt.Sprintf("http://127.0.0.1:%d/%s", h.port, shared),
		value: value,
		// Without connection reuse the transport never repeats a request.
		transport: &http.Transport{DisableKeepAlives: true},
		// No reply may use the challenge of the confirmation GET again.
		seen: map[string]bool{h.tokens[1]: true},
	}
}

// refuseFlags requires a usage error from the new helper itself, before it
// creates a journal. The CLI cannot pass these flags.
func (h *idleTrial) refuseFlags(t *testing.T, args ...string) {
	t.Helper()
	args = append(args, "-boot-inputs", h.kernel, h.root, h.base)
	p, r := h.launch(t, statusHandoffLimit, "", filepath.Join(h.bundle, probeCommand), args...)
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		t.Fatal("the helper did not refuse the flags in time")
	}
	if p.cmd.ProcessState.ExitCode() != 2 || !strings.HasPrefix(p.stderr.String(), "usage: stackfork-guest ") {
		t.Fatal("unexpected result for refused flags", p.cmd.ProcessState.ExitCode(), p.stderr.Len())
	}
	checkRest(t, r, "")
	if _, err := os.Lstat(h.journal); !os.IsNotExist(err) {
		t.Fatal("refused flags created a journal")
	}
}

// offered requires this turn on the shared URL of a sleeping guest. A HEAD, an
// invalid request and a GET for another turn must not wake it, change its disk
// or use the turn.
func (h *idleTrial) offered(t *testing.T, reads *trialReader, generation uint64, turn string, saved recovery.Disk, others ...string) {
	t.Helper()
	reads.wait(t.Context(), t, turn)
	reads.rejectOther(t.Context(), t)
	for _, other := range others {
		reads.refuse(t.Context(), t, http.StatusConflict, "", other)
	}
	reads.wait(t.Context(), t, turn)
	h.live(t, generation, recovery.Sleeping)
	if h.detached(t) != saved {
		t.Fatal("a status or refused request changed the sleeping disk")
	}
}

// event reads one fixed line. It takes only the bytes of that line, because the
// next one can come at once.
func (h *idleTrial) event(t *testing.T, r *os.File, want string) {
	t.Helper()
	if r.SetReadDeadline(time.Now().Add(idleURLLimit)) != nil {
		t.Fatal("cannot limit the wait for an event")
	}
	line := make([]byte, len(want)+len("\n"))
	if n, err := io.ReadFull(r, line); err != nil || string(line) != want+"\n" {
		t.Fatal("the CLI did not print the expected event", want, n)
	}
}
