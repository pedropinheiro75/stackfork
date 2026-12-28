//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

// Spelled out, so that a fault in the shared wording cannot hide.
const pairCLISaveUnprinted = "stackfork: guest API pair saved, but the result was not printed\n"

// TestStandalonePairVerifyCLI loses the result of a save and finishes one idle
// pair, both through the ordinary CLI. New processes then verify each pair without
// a client. The test needs the guest inputs, but no Docker client or daemon. No
// message here includes a URL, a digest or a private path.
func TestStandalonePairVerifyCLI(t *testing.T) {
	pair, prepared := newPairTrials(t)
	first := pair[0]
	first.refusePair(t, prepared.inputs, "verify")
	if !prepared.unused() {
		t.Fatal("a verification changed two unused preparations")
	}
	t.Log("the CLI refused to verify a pair that never ran")

	for _, form := range []struct {
		name, receipt string
		finish        func(t *testing.T)
	}{
		{"saved", pairReceiptFile, func(t *testing.T) {
			p, r := first.launchPair(t, prepared.inputs, "save")
			// The only reader goes away long before the result.
			if r.Close() != nil {
				t.Fatal("cannot close the output of the save")
			}
			awaitPairExit(t, p)
			if p.cmd.ProcessState.ExitCode() != 1 || p.stderr.String() != pairCLISaveUnprinted {
				t.Fatal("unexpected result of a save without a reader", p.cmd.ProcessState.ExitCode(), p.stderr.Len())
			}
			t.Log("the save finished, but nobody got its line")
		}},
		{"idle", pairIdleReceiptFile, func(t *testing.T) {
			p, r := first.launchPair(t, prepared.inputs, "idle")
			hosts := [2]string{pairHost(prepared.port(0)), pairHost(prepared.port(1))}
			for _, url := range splitIdleURLs(t, readPairLines(t, r, hosts[0], hosts[1], hosts[0]), hosts) {
				url.visitOnce(t)
			}
			first.succeeded(t, p)
			checkRest(t, r, pairCLIIdleVerified)
			t.Log("finished an idle pair")
		}},
	} {
		if !t.Run(form.name, func(t *testing.T) {
			awaitPairPorts(t, prepared)
			// Any doubt from here on ends the test. The cleanup then keeps both
			// states.
			for _, h := range pair {
				h.use = idleStarted
			}
			form.finish(t)
			checkVerified(t, pair, prepared, form.receipt)
			discardPair(t, pair, prepared, form.receipt)
		}) {
			return
		}
	}
}

// awaitPairExit allows for every boot of one call without visits.
func awaitPairExit(t *testing.T, p *serveProcess) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(pairURLLimit):
		t.Fatal("the CLI did not exit in time")
	}
}

// checkVerified verifies a finished pair several times, with refusals and failures
// in between. Nothing of it may change the pair, and a reopen still accepts it at
// the end.
func checkVerified(t *testing.T, pair [2]*idleTrial, prepared preparedPair, receiptName string) {
	t.Helper()
	first := pair[0]
	a, b := prepared.inputs[0], prepared.inputs[1]
	saved := pairSavedFiles(t, pair)
	checkouts := [2]string{treeDigest(t, a.Root), treeDigest(t, b.Root)}
	copies := deadReopenCopies(t)
	unchanged := func() {
		t.Helper()
		if !maps.Equal(saved, pairSavedFiles(t, pair)) || checkouts != [2]string{treeDigest(t, a.Root), treeDigest(t, b.Root)} {
			t.Fatal("a verification changed the saved pair or a checkout")
		}
		for _, path := range deadReopenCopies(t) {
			if !slices.Contains(copies, path) {
				t.Fatal("a helper left its copy of the disk")
			}
		}
		for i, h := range pair {
			if ports.Listening(h.port) {
				t.Fatal("a pair port is still open after the CLI exited", i)
			}
		}
	}
	verify := func() {
		t.Helper()
		awaitPairPorts(t, prepared)
		began := time.Now()
		p, r := first.launchPair(t, prepared.inputs, "verify")
		awaitPairExit(t, p)
		first.succeeded(t, p)
		// The line is the whole output, so no URL came out.
		checkRest(t, r, pairCLIReopened)
		unchanged()
		t.Logf("a new process verified both values without a visit in %s", time.Since(began).Round(time.Millisecond))
	}
	verify()

	for _, bad := range [][2]PairInput{{b, a}, {a, a}, {{a.Root, b.State}, {b.Root, a.State}}} {
		first.refusePair(t, bad, "verify")
	}
	store, err := recovery.OpenCommitted(prepared.path(0, pairState))
	if err != nil {
		t.Fatal("cannot hold the journal of the finished pair")
	}
	first.refusePair(t, prepared.inputs, "verify")
	if store.Close() != nil {
		t.Fatal("cannot release the journal of the finished pair")
	}
	for _, h := range pair {
		held := holdPairPort(t, h.port)
		first.refusePair(t, prepared.inputs, "verify")
		if held.Close() != nil {
			t.Fatal("cannot release the held port")
		}
	}
	pin := first.pin
	first.pin = strings.Repeat("0", len(pin))
	first.refusePair(t, prepared.inputs, "verify")
	first.pin = pin
	first.refusePair(t, prepared.inputs, "save")
	unchanged()
	t.Log("the CLI refused another order, a held journal, each busy port, another helper digest and a second save, and changed nothing")

	for _, lost := range []bool{false, true} {
		awaitPairPorts(t, prepared)
		p, r := first.launchPair(t, prepared.inputs, "verify")
		helper, guest := awaitSaveGuest(t, p)
		if _, err := recovery.OpenCommitted(prepared.path(0, pairState)); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatal("the helper does not hold the journal")
		}
		if lost {
			pairServeCLI{p: p, r: r, helper: helper}.lose(t)
		} else {
			interruptPair(t, p, pairCLINotVerified)
			checkRest(t, r, "")
			checkEnded(t, helper)
		}
		checkEnded(t, guest)
		unchanged()
	}
	t.Log("an interrupted verification and one that lost its CLI ended their guests, confirmed nothing and changed nothing")

	// Every check before the boot accepts this receipt.
	receipt := filepath.Join(prepared.path(0, pairState), receiptName)
	data, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal("cannot read the receipt of the finished pair")
	}
	writeTrialFile(t, receipt, wrongSecondValue(t, data))
	saved = pairSavedFiles(t, pair)
	awaitPairPorts(t, prepared)
	p, r := first.launchPair(t, prepared.inputs, "verify")
	awaitPairExit(t, p)
	if p.cmd.ProcessState.ExitCode() != 1 || p.stderr.String() != pairCLINotVerified {
		t.Fatal("unexpected result with a wrong digest", p.cmd.ProcessState.ExitCode(), p.stderr.Len())
	}
	checkRest(t, r, "")
	unchanged()
	writeTrialFile(t, receipt, data)
	saved = pairSavedFiles(t, pair)
	t.Log("a wrong digest of the second value confirmed nothing")

	verify()
	awaitPairPorts(t, prepared)
	p, r = first.launchPair(t, prepared.inputs, "reopen")
	for _, url := range readPairURLs(t, r, prepared) {
		url.visitOnce(t)
	}
	first.succeeded(t, p)
	checkRest(t, r, pairCLIReopened)
	unchanged()
	t.Log("a reopen still verified both values of the same saved pair")
}
