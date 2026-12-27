//go:build enginevm && enginecli

package apple

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// keepReceipt saves the sleeping record and the proof of an unused receipt.
// The returned function puts them back after a cancellation, so that one
// disposable trial can cancel more than once without another boot. Call it
// inside the subtest that cancels and pass that subtest's T.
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
