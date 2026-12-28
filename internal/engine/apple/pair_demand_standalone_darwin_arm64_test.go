//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

// Spelled out, so that a fault in the shared wording cannot hide.
const pairCLIServed = "both saved values verified on 3 visits\n"

// TestStandalonePairServeCLI finishes one plain and one idle pair through the
// ordinary CLI and serves each of them on demand. It checks that no launcher and
// no disk copy exists without a visit. The test needs the guest inputs, but no
// Docker client or daemon. No message here includes a URL, a digest or a private
// path.
func TestStandalonePairServeCLI(t *testing.T) {
	pair, prepared := newPairTrials(t)
	pair[0].refusePair(t, prepared.inputs, "serve", "2")
	if !prepared.unused() {
		t.Fatal("a serve changed two unused preparations")
	}
	t.Log("the CLI refused to serve a pair that never ran")
	eachFinishedPair(t, pair, prepared, func(t *testing.T) { checkServed(t, pair, prepared) })
}

// pairServeCLI is one serve through the CLI, with the helper that it started.
type pairServeCLI struct {
	p      *serveProcess
	r      *os.File
	urls   [2]*statusServer
	helper int
}

// checkServed serves a finished pair several times, with refusals and failures
// in between. Nothing of it may change the pair, and a reopen still accepts it
// at the end.
func checkServed(t *testing.T, pair [2]*idleTrial, prepared preparedPair) {
	t.Helper()
	first := pair[0]
	a, b := prepared.inputs[0], prepared.inputs[1]
	saved := pairSavedFiles(t, pair)
	checkouts := [2]string{treeDigest(t, a.Root), treeDigest(t, b.Root)}
	copies := deadReopenCopies(t)
	unchanged := func() {
		t.Helper()
		if !maps.Equal(saved, pairSavedFiles(t, pair)) || checkouts != [2]string{treeDigest(t, a.Root), treeDigest(t, b.Root)} {
			t.Fatal("a serve changed the saved pair or a checkout")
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
	open := func(visits string) pairServeCLI {
		t.Helper()
		awaitPairPorts(t, prepared)
		began := time.Now()
		p, r := first.launchPair(t, prepared.inputs, "serve", visits)
		s := pairServeCLI{p: p, r: r, urls: readPairURLs(t, r, prepared)}
		t.Logf("a new process published both private URLs without a guest in %s", time.Since(began).Round(time.Millisecond))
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
			t.Fatal("the CLI did not exit after a failed serve")
		}
		if s.p.cmd.ProcessState.ExitCode() != 1 || s.p.stderr.String() != pairCLINotServed {
			t.Fatal("unexpected result of a failed serve", s.p.cmd.ProcessState.ExitCode(), s.p.stderr.Len())
		}
		checkRest(t, s.r, "")
		unchanged()
	}

	s := open("3")
	if _, err := recovery.OpenCommitted(prepared.path(0, pairState)); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal("the helper does not hold the journal")
	}
	refuseCrossed(t, s.urls)
	s.checkIdle(t)
	for range 2 {
		began := time.Now()
		s.urls[1].visitOnce(t)
		t.Logf("the second project verified both values in a new guest in %s", time.Since(began).Round(time.Millisecond))
		s.checkIdle(t)
	}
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
	checkRest(t, s.r, pairCLIServed)
	unchanged()
	t.Log("three visits in any order verified both values, and refused requests used no visit")

	for _, bad := range [][2]PairInput{{b, a}, {a, a}, {{a.Root, b.State}, {b.Root, a.State}}} {
		first.refusePair(t, bad, "serve", "1")
	}
	store, err := recovery.OpenCommitted(prepared.path(0, pairState))
	if err != nil {
		t.Fatal("cannot hold the journal of the finished pair")
	}
	first.refusePair(t, prepared.inputs, "serve", "1")
	if store.Close() != nil {
		t.Fatal("cannot release the journal of the finished pair")
	}
	awaitPairPorts(t, prepared)
	for _, h := range pair {
		held := holdPairPort(t, h.port)
		first.refusePair(t, prepared.inputs, "serve", "1")
		if held.Close() != nil {
			t.Fatal("cannot release the held port")
		}
	}
	pin := first.pin
	first.pin = strings.Repeat("0", len(pin))
	first.refusePair(t, prepared.inputs, "serve", "1")
	first.pin = pin
	unchanged()
	t.Log("the CLI refused another order, a held journal, each busy port and another helper digest, and changed nothing")

	s = open("4")
	if s.p.cmd.Process.Signal(os.Interrupt) != nil {
		t.Fatal("cannot interrupt the CLI")
	}
	failed(s)
	t.Log("an interrupted serve confirmed nothing and changed nothing")

	s = open("1")
	s.lose(t)
	unchanged()
	t.Log("the helper of a killed CLI closed both ports and exited without a guest")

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
	s = open("2")
	s.urls[0].failOnce(t)
	failed(s)
	writeTrialFile(t, receipt, data)
	saved = pairSavedFiles(t, pair)
	t.Log("a wrong digest of the second value also failed a visit to the first project")

	awaitPairPorts(t, prepared)
	p, r := first.launchPair(t, prepared.inputs, "reopen")
	for _, url := range readPairURLs(t, r, prepared) {
		url.visitOnce(t)
	}
	first.succeeded(t, p)
	checkRest(t, r, pairCLIReopened)
	unchanged()
	t.Log("a reopen still verified both values of the same saved pair")
}

// checkIdle requires a live helper without a launcher or a copy of the disk.
func (s pairServeCLI) checkIdle(t *testing.T) {
	t.Helper()
	if syscall.Kill(s.helper, 0) != nil {
		t.Fatal("the helper is gone")
	}
	if left := childProcesses(t, s.helper); len(left) != 0 {
		t.Fatal("a process runs without a visit", len(left))
	}
	left, err := filepath.Glob(fmt.Sprintf("/private/tmp/sf-reopen-%d-*", s.helper))
	if err != nil || len(left) != 0 {
		t.Fatal("a disk copy exists without a visit", len(left))
	}
}

// lose kills only the CLI. Its helper must notice that and exit by itself. The
// killed CLI cannot remove its private copy of the helper, so this does.
func (s pairServeCLI) lose(t *testing.T) {
	t.Helper()
	out, err := exec.Command("/bin/ps", "-o", "comm=", "-p", strconv.Itoa(s.helper)).Output()
	if err != nil {
		t.Fatal("cannot identify the helper")
	}
	program := strings.TrimSpace(string(out))
	dir := filepath.Dir(program)
	if filepath.Base(program) != probeCommand || filepath.Dir(dir) != "/private/tmp" || !strings.HasPrefix(filepath.Base(dir), "sf-pair-") {
		t.Fatal("unexpected helper of the CLI")
	}
	if s.p.cmd.Process.Kill() != nil {
		t.Fatal("cannot kill the CLI")
	}
	select {
	case <-s.p.done:
	case <-time.After(30 * time.Second):
		t.Fatal("the killed CLI did not exit")
	}
	for limit := time.Now().Add(15 * time.Second); syscall.Kill(s.helper, 0) != syscall.ESRCH; {
		if time.Now().After(limit) {
			t.Fatal("the helper outlived its owner")
		}
		time.Sleep(50 * time.Millisecond)
	}
	checkRest(t, s.r, "")
	if os.RemoveAll(dir) != nil {
		t.Fatal("kept the helper copy of the killed CLI")
	}
}

// childProcesses lists the direct children of one process.
func childProcesses(t *testing.T, pid int) (children []int) {
	t.Helper()
	out, err := exec.Command("/usr/bin/pgrep", "-P", strconv.Itoa(pid)).Output()
	// pgrep exits with status 1 if it finds nothing.
	var exit *exec.ExitError
	if err != nil && !(errors.As(err, &exit) && exit.ExitCode() == 1) {
		t.Fatal("cannot list the child processes")
	}
	for _, field := range strings.Fields(string(out)) {
		child, err := strconv.Atoi(field)
		if err != nil {
			t.Fatal("unexpected process ID")
		}
		children = append(children, child)
	}
	return children
}
