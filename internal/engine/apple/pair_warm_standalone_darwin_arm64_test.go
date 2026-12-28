//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"errors"
	"fmt"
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
const pairCLIWarmed = "both saved values verified on 3 visits in a warm session\n"

// TestStandalonePairWarmCLI finishes one plain and one idle pair through the
// ordinary CLI and serves each of them in a warm session. It checks which visits
// share a guest and that an idle guest goes away. The test needs the guest
// inputs, but no Docker client or daemon. No message here includes a URL, a
// digest or a private path.
func TestStandalonePairWarmCLI(t *testing.T) {
	pair, prepared := newPairTrials(t)
	pair[0].refusePair(t, prepared.inputs, "warm", "2")
	if !prepared.unused() {
		t.Fatal("a warm session changed two unused preparations")
	}
	t.Log("the CLI refused a warm session of a pair that never ran")
	eachFinishedPair(t, pair, prepared, func(t *testing.T) { checkWarmed(t, pair, prepared) })
}

// checkWarmed serves a finished pair in several warm sessions, with refusals and
// failures in between. Nothing of it may change the pair, and the earlier forms
// still accept it at the end.
func checkWarmed(t *testing.T, pair [2]*idleTrial, prepared preparedPair) {
	t.Helper()
	first := pair[0]
	a, b := prepared.inputs[0], prepared.inputs[1]
	saved := pairSavedFiles(t, pair)
	checkouts := [2]string{treeDigest(t, a.Root), treeDigest(t, b.Root)}
	copies := deadReopenCopies(t)
	unchanged := func() {
		t.Helper()
		if !maps.Equal(saved, pairSavedFiles(t, pair)) || checkouts != [2]string{treeDigest(t, a.Root), treeDigest(t, b.Root)} {
			t.Fatal("a warm session changed the saved pair or a checkout")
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
	open := func(mode ...string) pairServeCLI {
		t.Helper()
		awaitPairPorts(t, prepared)
		p, r := first.launchPair(t, prepared.inputs, mode...)
		s := pairServeCLI{p: p, r: r, urls: readPairURLs(t, r, prepared)}
		helpers := childProcesses(t, p.cmd.Process.Pid)
		if len(helpers) != 1 {
			t.Fatal("expected one helper of the CLI", len(helpers))
		}
		s.helper = helpers[0]
		s.checkIdle(t)
		return s
	}
	failed := func(s pairServeCLI) {
		t.Helper()
		select {
		case <-s.p.done:
		case <-time.After(30 * time.Second):
			t.Fatal("the CLI did not exit after a failed warm session")
		}
		if s.p.cmd.ProcessState.ExitCode() != 1 || s.p.stderr.String() != pairCLINotServed {
			t.Fatal("unexpected result of a failed warm session", s.p.cmd.ProcessState.ExitCode(), s.p.stderr.Len())
		}
		checkRest(t, s.r, "")
		unchanged()
	}

	s := open("warm", "3")
	if _, err := recovery.OpenCommitted(prepared.path(0, pairState)); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal("the helper does not hold the journal")
	}
	refuseCrossed(t, s.urls)
	for _, url := range s.urls {
		prefetch := strings.TrimSuffix(url.request(), "\r\n") + "Sec-Purpose: prefetch\r\n\r\n"
		if got, err := exchange(url.host, prefetch); err != nil || got != demandMissing {
			t.Fatal("a prefetch was not refused", len(got))
		}
	}
	s.checkIdle(t)
	began := time.Now()
	s.urls[1].visitOnce(t)
	t.Logf("the first visit verified both values in a new guest in %s", time.Since(began).Round(time.Millisecond))
	guest := s.launcher(t)
	began = time.Now()
	s.urls[1].visitOnce(t)
	t.Logf("the second visit verified both values again in %s", time.Since(began).Round(time.Millisecond))
	if s.launcher(t) != guest {
		t.Fatal("the second visit got another guest")
	}
	began = time.Now()
	s.awaitIdle(t)
	t.Logf("the idle guest and its disk copy were gone after %s", time.Since(began).Round(time.Millisecond))
	// Two clients want the last visit, one at each URL.
	answers := make(chan string, len(s.urls))
	for _, url := range s.urls {
		go func() {
			got, _ := exchange(url.host, url.request())
			answers <- got
		}()
	}
	replies := []string{<-answers, <-answers}
	if !slices.Contains(replies, pairVerifiedReply) || !slices.Contains(replies, demandBusy) {
		t.Fatal("the last visit had no single winner", len(replies[0]), len(replies[1]))
	}
	first.succeeded(t, s.p)
	checkRest(t, s.r, pairCLIWarmed)
	unchanged()
	t.Log("three visits used two guests, and refused requests used no visit")

	first.refusePair(t, [2]PairInput{b, a}, "warm", "1")
	store, err := recovery.OpenCommitted(prepared.path(0, pairState))
	if err != nil {
		t.Fatal("cannot hold the journal of the finished pair")
	}
	first.refusePair(t, prepared.inputs, "warm", "1")
	if store.Close() != nil {
		t.Fatal("cannot release the journal of the finished pair")
	}
	awaitPairPorts(t, prepared)
	for _, h := range pair {
		held := holdPairPort(t, h.port)
		first.refusePair(t, prepared.inputs, "warm", "1")
		if held.Close() != nil {
			t.Fatal("cannot release the held port")
		}
	}
	unchanged()
	t.Log("the CLI refused another order, a held journal and each busy port, and changed nothing")

	s = open("warm", "4")
	s.urls[0].visitOnce(t)
	s.launcher(t)
	if s.p.cmd.Process.Signal(os.Interrupt) != nil {
		t.Fatal("cannot interrupt the CLI")
	}
	failed(s)
	t.Log("an interrupt beside a live guest confirmed nothing and changed nothing")

	s = open("warm", "2")
	s.urls[1].visitOnce(t)
	guest = s.launcher(t)
	s.lose(t)
	for limit := time.Now().Add(15 * time.Second); syscall.Kill(guest, 0) != syscall.ESRCH; {
		if time.Now().After(limit) {
			t.Fatal("the guest outlived its owner")
		}
		time.Sleep(50 * time.Millisecond)
	}
	unchanged()
	t.Log("the helper of a killed CLI ended its live guest, closed both ports and exited")

	// Every check before the boot accepts this receipt. The wrong digest belongs
	// to the second value, and the visit asks for the first project.
	receipt := filepath.Join(prepared.path(0, pairState), pairReceiptFile)
	if _, err := os.Lstat(receipt); os.IsNotExist(err) {
		receipt = filepath.Join(prepared.path(0, pairState), pairIdleReceiptFile)
	}
	data, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal("cannot read the receipt of the finished pair")
	}
	writeTrialFile(t, receipt, wrongSecondValue(t, data))
	saved = pairSavedFiles(t, pair)
	s = open("warm", "2")
	s.urls[0].failOnce(t)
	failed(s)
	writeTrialFile(t, receipt, data)
	saved = pairSavedFiles(t, pair)
	t.Log("a wrong digest of the second value also failed a visit to the first project")

	// To go back, use the earlier forms with the same files.
	s = open("serve", "1")
	s.urls[1].visitOnce(t)
	first.succeeded(t, s.p)
	checkRest(t, s.r, "both saved values verified on one visit\n")
	unchanged()
	awaitPairPorts(t, prepared)
	p, r := first.launchPair(t, prepared.inputs, "reopen")
	for _, url := range readPairURLs(t, r, prepared) {
		url.visitOnce(t)
	}
	first.succeeded(t, p)
	checkRest(t, r, pairCLIReopened)
	unchanged()
	t.Log("a serve and a reopen still verified both values of the same saved pair")
}

// copies counts the disk copies of this helper.
func (s pairServeCLI) copies(t *testing.T) int {
	t.Helper()
	found, err := filepath.Glob(fmt.Sprintf("/private/tmp/sf-reopen-%d-*", s.helper))
	if err != nil {
		t.Fatal("cannot list the disk copies of the helper")
	}
	return len(found)
}

// launcher returns the process of the only live guest, right after a reply.
func (s pairServeCLI) launcher(t *testing.T) int {
	t.Helper()
	guests := childProcesses(t, s.helper)
	if len(guests) != 1 || s.copies(t) != 1 {
		t.Fatal("expected one live guest with one disk copy", len(guests), s.copies(t))
	}
	return guests[0]
}

// awaitIdle returns once the helper waits without a guest. It sends nothing,
// because a request could start a boot.
func (s pairServeCLI) awaitIdle(t *testing.T) {
	t.Helper()
	for limit := time.Now().Add(15 * time.Second); len(childProcesses(t, s.helper)) != 0 || s.copies(t) != 0; {
		if time.Now().After(limit) {
			t.Fatal("the idle guest did not end")
		}
		time.Sleep(20 * time.Millisecond)
	}
	s.checkIdle(t)
}
