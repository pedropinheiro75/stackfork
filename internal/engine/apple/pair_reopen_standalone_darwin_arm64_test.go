//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
)

const (
	// Spelled out, so that a fault in the shared wording cannot hide.
	pairCLIReopened = "both saved values verified on a private copy\n"

	// An old connection can keep a port from an exclusive bind for 30 seconds.
	pairPortLimit = 45 * time.Second
)

// TestStandalonePairReopenCLI finishes one plain and one idle pair through the
// ordinary CLI and reopens each of them twice. Every call is a new process. The
// test needs the guest inputs, but no Docker client or daemon. No message here
// includes a URL, a digest or a private path.
func TestStandalonePairReopenCLI(t *testing.T) {
	pair, prepared := newPairTrials(t)
	first := pair[0]
	first.refusePair(t, prepared.inputs, "reopen")
	if !prepared.unused() {
		t.Fatal("a reopen changed two unused preparations")
	}
	t.Log("the CLI refused to reopen a pair that never ran")
	eachFinishedPair(t, pair, prepared, func(t *testing.T) { checkReopened(t, pair, prepared) })
}

// eachFinishedPair finishes one plain and one idle trial of these preparations
// through the CLI. After each of them it runs check and removes the files of the
// trial.
func eachFinishedPair(t *testing.T, pair [2]*idleTrial, prepared preparedPair, check func(t *testing.T)) {
	t.Helper()
	first := pair[0]
	for _, form := range []struct {
		name, receipt, verified string
		mode                    []string
	}{
		{"plain", pairReceiptFile, pairCLIVerified, nil},
		{"idle", pairIdleReceiptFile, pairCLIIdleVerified, []string{"idle"}},
	} {
		passed := t.Run(form.name, func(t *testing.T) {
			// Any doubt from here on ends the test. The cleanup then keeps both
			// states.
			for _, h := range pair {
				h.use = idleStarted
			}
			awaitPairPorts(t, prepared)
			p, r := first.launchPair(t, prepared.inputs, form.mode...)
			hosts := [2]string{pairHost(prepared.port(0)), pairHost(prepared.port(1))}
			if form.mode == nil {
				for _, url := range splitPairURLs(t, readPairLines(t, r, hosts[:]...), hosts) {
					url.visitOnce(t)
				}
			} else {
				for _, url := range splitIdleURLs(t, readPairLines(t, r, hosts[0], hosts[1], hosts[0]), hosts) {
					url.visitOnce(t)
				}
			}
			first.succeeded(t, p)
			checkRest(t, r, form.verified)
			t.Log("finished the pair that the next processes read")

			check(t)

			// The guests have ended, so the files of the trial are no longer
			// needed. Without them both preparations are unused again.
			if err := removePairFiles(prepared, form.receipt); err != nil {
				t.Fatal(err)
			}
			if !prepared.unused() {
				t.Fatal("the reopened pair left something behind")
			}
			for _, h := range pair {
				h.use = idleUnused
			}
		})
		if !passed {
			return
		}
	}
}

// checkReopened reopens a finished pair twice, with refusals and one
// interruption in between. Nothing of it may change the pair. The last parts
// damage the receipt in two ways and restore it in between.
func checkReopened(t *testing.T, pair [2]*idleTrial, prepared preparedPair) {
	t.Helper()
	first := pair[0]
	a, b := prepared.inputs[0], prepared.inputs[1]
	saved := pairSavedFiles(t, pair)
	checkouts := [2]string{treeDigest(t, a.Root), treeDigest(t, b.Root)}
	copies := deadReopenCopies(t)
	unchanged := func() {
		t.Helper()
		if !maps.Equal(saved, pairSavedFiles(t, pair)) || checkouts != [2]string{treeDigest(t, a.Root), treeDigest(t, b.Root)} {
			t.Fatal("a reopen changed the saved pair or a checkout")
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
	open := func() (*serveProcess, *os.File, [2]*statusServer) {
		t.Helper()
		awaitPairPorts(t, prepared)
		began := time.Now()
		p, r := first.launchPair(t, prepared.inputs, "reopen")
		urls := readPairURLs(t, r, prepared)
		t.Logf("a new process published both private URLs after one boot in %s", time.Since(began).Round(time.Millisecond))
		return p, r, urls
	}
	verify := func(p *serveProcess, r *os.File) {
		t.Helper()
		first.succeeded(t, p)
		checkRest(t, r, pairCLIReopened)
		unchanged()
	}

	failed := func(p *serveProcess, r *os.File) {
		t.Helper()
		select {
		case <-p.done:
		case <-time.After(30 * time.Second):
			t.Fatal("the CLI did not exit after a failed reopen")
		}
		if p.cmd.ProcessState.ExitCode() != 1 || p.stderr.String() != pairCLINotReopened {
			t.Fatal("unexpected result of a failed reopen", p.cmd.ProcessState.ExitCode(), p.stderr.Len())
		}
		checkRest(t, r, "")
		unchanged()
	}

	p, r, urls := open()
	if _, err := recovery.OpenCommitted(prepared.path(0, pairState)); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatal("the helper does not hold the journal")
	}
	refuseCrossed(t, urls)
	urls[1].quietly(t, demandBusy)
	urls[0].visitOnce(t)
	urls[0].quietly(t, demandBusy)
	urls[1].visitOnce(t)
	verify(p, r)
	t.Log("the first reopen verified both values, and refused requests used no visit")

	for _, bad := range [][2]PairInput{{b, a}, {a, a}, {{a.Root, b.State}, {b.Root, a.State}}} {
		first.refusePair(t, bad, "reopen")
	}
	store, err := recovery.OpenCommitted(prepared.path(0, pairState))
	if err != nil {
		t.Fatal("cannot hold the journal of the finished pair")
	}
	first.refusePair(t, prepared.inputs, "reopen")
	if store.Close() != nil {
		t.Fatal("cannot release the journal of the finished pair")
	}
	awaitPairPorts(t, prepared)
	for _, h := range pair {
		held := holdPairPort(t, h.port)
		first.refusePair(t, prepared.inputs, "reopen")
		if held.Close() != nil {
			t.Fatal("cannot release the held port")
		}
	}
	first.refusePair(t, prepared.inputs)
	first.refusePair(t, prepared.inputs, "idle")
	unchanged()
	t.Log("the CLI refused another order, a held journal, each busy port and both trials, and changed nothing")

	p, r, _ = open()
	if p.cmd.Process.Signal(os.Interrupt) != nil {
		t.Fatal("cannot interrupt the CLI")
	}
	failed(p, r)
	t.Log("an interrupted reopen confirmed nothing and changed nothing")

	p, r, again := open()
	for i, url := range again {
		if url.target == urls[i].target {
			t.Fatal("a new process published a used path", i)
		}
		url.visitOnce(t)
	}
	verify(p, r)
	t.Log("the second reopen verified both values of the same saved pair")

	receipt := filepath.Join(prepared.path(0, pairState), pairReceiptFile)
	if _, err := os.Lstat(receipt); os.IsNotExist(err) {
		receipt = filepath.Join(prepared.path(0, pairState), pairIdleReceiptFile)
	}
	data, err := os.ReadFile(receipt)
	if err != nil {
		t.Fatal("cannot read the receipt of the finished pair")
	}

	// Every check before the boot accepts this receipt. The wrong digest can only
	// show up at the visit that reads the second value.
	intact := saved
	writeTrialFile(t, receipt, wrongSecondValue(t, data))
	saved = pairSavedFiles(t, pair)
	p, r, urls = open()
	urls[0].visitOnce(t)
	urls[1].failOnce(t)
	failed(p, r)
	t.Log("a wrong digest of the second value failed at its own visit, and the reopen confirmed nothing")

	writeTrialFile(t, receipt, data)
	saved = pairSavedFiles(t, pair)
	if len(saved) != len(intact) {
		t.Fatal("the restored pair has other files")
	}
	for path, file := range saved {
		if path != receipt && file != intact[path] {
			t.Fatal("another file changed with the receipt")
		}
	}
	p, r, urls = open()
	for _, url := range urls {
		url.visitOnce(t)
	}
	verify(p, r)
	t.Log("a reopen with the restored receipt verified both values")

	writeTrialFile(t, receipt, append(data, '\n'))
	saved = pairSavedFiles(t, pair)
	first.refusePair(t, prepared.inputs, "reopen")
	unchanged()
	t.Log("the CLI refused a damaged receipt and left it as it was")
}

// visitOnce requires one verified reply.
func (s *statusServer) visitOnce(t *testing.T) {
	t.Helper()
	if got, err := s.readOnce(t, len(pairVerifiedReply)); err != nil || got != pairVerifiedReply {
		t.Fatal("unexpected reply to a pair request", len(got))
	}
}

// failOnce requires the reply to a failed visit. The CLI sends nothing if the
// time for the visits ends first.
func (s *statusServer) failOnce(t *testing.T) {
	t.Helper()
	if got, _ := s.readOnce(t, len(demandFailed)); got != demandFailed && got != "" {
		t.Fatal("unexpected reply to a failed pair request", len(got))
	}
}

// readOnce sends one GET, reads up to size bytes and closes first. An old
// connection of the server would keep the port from the next process.
func (s *statusServer) readOnce(t *testing.T, size int) (string, error) {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", s.host, 2*time.Second)
	if err != nil {
		t.Fatal("cannot connect to a pair port")
	}
	defer conn.Close()
	if conn.SetDeadline(time.Now().Add(20*time.Second)) != nil {
		t.Fatal("cannot limit a pair request")
	}
	got := make([]byte, size)
	if _, err := io.WriteString(conn, s.request()); err != nil {
		t.Fatal("cannot send a pair request")
	}
	n, err := io.ReadFull(conn, got)
	return string(got[:n]), err
}

// awaitPairPorts returns once an exclusive bind of both saved ports works.
func awaitPairPorts(t *testing.T, p preparedPair) {
	t.Helper()
	limit := time.Now().Add(pairPortLimit)
	for i := range p.apps {
		for proxy.LoopbackPortBusy(p.port(i)) {
			if time.Now().After(limit) {
				t.Fatal("a pair port stayed busy", i)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

// deadReopenCopies lists the disk copies of helpers that no longer run. Another
// session can have its own.
func deadReopenCopies(t *testing.T) (dead []string) {
	t.Helper()
	found, err := filepath.Glob("/private/tmp/sf-reopen-*")
	if err != nil {
		t.Fatal("cannot list the private disk copies")
	}
	for _, path := range found {
		id, _, _ := strings.Cut(strings.TrimPrefix(filepath.Base(path), "sf-reopen-"), "-")
		if pid, err := strconv.Atoi(id); err == nil && pid > 0 && syscall.Kill(pid, 0) == syscall.ESRCH {
			dead = append(dead, path)
		}
	}
	return dead
}
