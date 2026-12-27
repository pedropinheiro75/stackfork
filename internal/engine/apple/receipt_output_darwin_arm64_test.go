//go:build enginevm && enginecli

package apple

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

// keepReceipt saves the sleeping record and the proof of an unused receipt.
// The returned function puts them back after a stop, so that one disposable
// trial can spend its receipt more than once without another boot. Call it
// inside the subtest that spends the receipt and pass that subtest's T.
func keepReceipt(t *testing.T, proof string) (putBack func(*testing.T)) {
	t.Helper()
	files := make(map[string][]byte)
	for _, path := range []string{filepath.Join(filepath.Dir(proof), "volume-00000001"), proof} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		files[path] = data
	}
	return func(t *testing.T) {
		t.Helper()
		for path, data := range files {
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// checkBlockedReceipt runs one receipt command with a full stdout that
// nobody reads. A refusal explains itself on stderr. Accepted work must give
// up on its line, exit with status 1 and print nothing.
func checkBlockedReceipt(t *testing.T, h serveHelper, command, code string) {
	t.Helper()
	r, w := servePipe(t)
	filled := fillPipe(t, w)
	p := h.start(t, strings.Repeat("0", 64)+"\n", w, nil, h.args(command)...)
	p.wait(t, 1, "guest probe failed\n")

	start := time.Now()
	p = h.start(t, code+"\n", w, nil, h.args(command)...)
	p.wait(t, 1, "")
	if elapsed := time.Since(start); elapsed < serveOutputLimit {
		t.Fatal("the helper did not wait for its output", elapsed)
	}
	checkFilled(t, r, w, filled)
}

// checkFailedReceipt runs one receipt command with a stdout that refuses
// every write at once.
func checkFailedReceipt(t *testing.T, h serveHelper, command, code string) {
	t.Helper()
	stdout, err := os.Open(os.DevNull) // read-only
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	p := h.start(t, code+"\n", stdout, nil, h.args(command)...)
	p.wait(t, 1, "")
}

// checkBlockedReopen runs recover or resume with a full stdout that nobody
// reads. A wrong code must still explain itself on stderr and keep the proof.
// The right code spends the proof before the URL. The helper must then give
// up on the URL, exit with status 1 and print nothing.
func checkBlockedReopen(t *testing.T, h serveHelper, command, code, proof string) {
	t.Helper()
	r, w := servePipe(t)
	filled := fillPipe(t, w)
	p := h.start(t, strings.Repeat("0", 64)+"\n", w, nil, h.args(command)...)
	p.wait(t, 1, "guest probe failed\n")
	if _, err := os.Lstat(proof); err != nil {
		t.Fatal("a refused code spent the proof", err)
	}

	p = h.start(t, code+"\n", w, nil, h.args(command)...)
	unspent := awaitSpent(t, p, proof)
	p.wait(t, 1, "")
	if elapsed := time.Since(unspent); elapsed < serveOutputLimit {
		t.Fatal("the helper did not wait for its output", elapsed)
	}
	checkFilled(t, r, w, filled)
}

// checkFailedReopen runs recover or resume with a stdout that refuses every
// write at once.
func checkFailedReopen(t *testing.T, h serveHelper, command, code, proof string) {
	t.Helper()
	stdout, err := os.Open(os.DevNull) // read-only
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	p := h.start(t, code+"\n", stdout, nil, h.args(command)...)
	awaitSpent(t, p, proof)
	p.wait(t, 1, "")
}

// awaitSpent returns once the helper has removed the proof. This separates a
// spent code from an early refusal, and the wait for old connections on the
// port from the wait for the output. The result is the last time that the
// proof was still there, so the helper cannot have tried to print before it.
func awaitSpent(t *testing.T, p *serveProcess, proof string) (unspent time.Time) {
	t.Helper()
	unspent = time.Now()
	// The helper can wait 90 seconds for the port.
	limit := time.After(2 * time.Minute)
	for exited := false; ; {
		now := time.Now()
		if _, err := os.Lstat(proof); os.IsNotExist(err) {
			return unspent
		} else if err != nil {
			t.Fatal(err)
		}
		if exited {
			t.Fatal("the helper exited before it spent the proof", p.cmd.ProcessState, p.stderr.Len())
		}
		unspent = now
		select {
		case <-p.done:
			// The proof can go just before the exit. Look once more.
			exited = true
		case <-limit:
			t.Fatal("the helper did not spend the proof")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// checkReopenReleased requires a free port and a journal that another owner can
// open, with no interrupted update. Call it after the helper has exited.
func checkReopenReleased(t *testing.T, journal string, port int) {
	t.Helper()
	if ports.Listening(port) || ports.Bound(port) {
		t.Fatal("the helper left the port in use")
	}
	store, err := recovery.OpenCommitted(journal)
	if err != nil {
		t.Fatal("the helper left the journal in use", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}
