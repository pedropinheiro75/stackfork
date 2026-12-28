//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

// Spelled out, so that a fault in the shared wording cannot hide.
const pairCLIIdleVerified = "both saved values verified after an idle wake\n"

// TestStandalonePairIdleCLI runs the idle trial of two prepared API samples
// through the ordinary CLI. The first project sleeps while the second one
// answers, and one new URL wakes it in the same guest. The test needs the guest
// inputs, but no Docker client or daemon. No message here includes a URL, a
// digest or a private path.
func TestStandalonePairIdleCLI(t *testing.T) {
	pair, prepared := newPairTrials(t)
	first, second := pair[0], pair[1]
	var checkouts [2]string
	for i, h := range pair {
		checkouts[i] = treeDigest(t, h.root)
	}
	unused := pairSavedFiles(t, pair)
	a, b := prepared.inputs[0], prepared.inputs[1]
	for _, bad := range [][2]PairInput{{a, a}, {{a.Root, b.State}, {b.Root, a.State}}} {
		first.refusePair(t, bad, "idle")
	}
	for _, h := range pair {
		held := holdPairPort(t, h.port)
		first.refusePair(t, prepared.inputs, "idle")
		if held.Close() != nil {
			t.Fatal("cannot release the held port")
		}
	}
	if !maps.Equal(unused, pairSavedFiles(t, pair)) || !prepared.unused() {
		t.Fatal("a refused idle pair changed a preparation")
	}
	t.Log("the CLI refused duplicate and crossed projects and each busy port, and changed nothing")

	// Any doubt from here on ends the test. The cleanup then keeps both states.
	first.use, second.use = idleStarted, idleStarted
	began := time.Now()
	p, r := first.launchPair(t, prepared.inputs, "idle")
	hosts := [2]string{pairHost(prepared.port(0)), pairHost(prepared.port(1))}
	urls := splitIdleURLs(t, readPairLines(t, r, hosts[0], hosts[1], hosts[0]), hosts)
	t.Logf("the CLI published three private URLs after three boots in %s", time.Since(began).Round(time.Millisecond))
	first.pairLive(t, prepared, 4, recovery.Ready)
	refuseCrossed(t, [2]*statusServer{urls[0], urls[1]})
	urls[2].quietly(t, demandMissing)
	urls[1].quietly(t, demandBusy)

	asked := time.Now()
	urls[0].quietly(t, pairVerifiedReply)
	t.Log("the first project verified its value, and crossed and early requests used no visit")
	// Send this at once. Its reply comes only while the first project sleeps.
	urls[1].quietly(t, pairVerifiedReply)
	if time.Since(asked) < pairQuiet {
		t.Fatal("the first project slept without its quiet time")
	}
	first.pairLive(t, prepared, 4, recovery.Sleeping)
	t.Logf("the second project verified its value alone, %s after the first request", time.Since(asked).Round(time.Millisecond))

	urls[0].quietly(t, demandMissing)
	urls[1].quietly(t, demandBusy)
	refuseCrossed(t, [2]*statusServer{urls[2], urls[1]})
	first.pairLive(t, prepared, 4, recovery.Sleeping)
	t.Log("used and crossed requests did not wake the first project")

	woken := time.Now()
	urls[2].quietly(t, pairVerifiedReply)
	t.Logf("the first project woke and verified its value in %s", time.Since(woken).Round(time.Millisecond))
	first.succeeded(t, p)
	checkRest(t, r, pairCLIIdleVerified)
	t.Logf("the CLI confirmed the idle wake in %s", time.Since(began).Round(time.Millisecond))

	for i, h := range pair {
		if ports.Listening(h.port) {
			t.Fatal("a pair port is still open after the CLI exited", i)
		}
		if h.prepared.current(h.root, h.base) != nil || treeDigest(t, h.root) != checkouts[i] {
			t.Fatal("a checkout or its preparation changed", i)
		}
	}
	checkPairRecords(t, prepared, 5, 4)
	checkPairIdleReceipt(t, prepared)
	t.Log("only the first project advanced, both ports are closed, and the receipt matches the detached disk")

	used := pairSavedFiles(t, pair)
	for _, inputs := range [][2]PairInput{prepared.inputs, {b, a}} {
		first.refusePair(t, inputs, "idle")
		first.refusePair(t, inputs)
	}
	if !maps.Equal(used, pairSavedFiles(t, pair)) {
		t.Fatal("a refused later trial changed the used pair")
	}
	t.Log("the CLI refused both trials in both orders and changed nothing")

	// The guest has ended, so its files are no longer needed. The shared
	// cleanup then requires two unused preparations.
	if err := removePairFiles(prepared, pairIdleReceiptFile); err != nil {
		t.Fatal(err)
	}
	first.use, second.use = idleUnused, idleUnused
}

// pairLive checks a private copy of both records, because the helper holds the
// lock of the journal. The second project is always ready at generation 4.
func (h *idleTrial) pairLive(t *testing.T, p preparedPair, generation uint64, phase recovery.Phase) {
	t.Helper()
	dir, err := os.MkdirTemp(h.work, "journal-")
	if err != nil {
		t.Fatal("cannot create a directory for the copied records")
	}
	var want [2]recovery.Record
	for i := range want {
		want[i] = recovery.Record{Key: recovery.Key{Project: p.owner(i), Volume: uint32(i + 1)}, Generation: 4, Phase: recovery.Ready}
		name := fmt.Sprintf("volume-%08x", i+1)
		record, err := boundedFile(filepath.Join(p.path(0, pairState), name), true, 128)
		if err != nil {
			t.Fatal("cannot read a pair record", i)
		}
		writeTrialFile(t, filepath.Join(dir, name), record)
	}
	want[0].Generation, want[0].Phase = generation, phase
	store, err := recovery.OpenCommitted(dir)
	if err != nil {
		t.Fatal("cannot open the copied records")
	}
	defer store.Close()
	for i, record := range want {
		if got, err := store.Load(record.Key); err != nil || got != record {
			t.Fatal("unexpected pair generation or phase", i, got.Generation, got.Phase)
		}
	}
}
