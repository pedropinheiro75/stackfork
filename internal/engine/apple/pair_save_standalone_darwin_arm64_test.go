//go:build enginevm && enginecli && enginehandoff

package apple

import (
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
const (
	pairCLISaved      = "both saved values verified before the first visit\n"
	pairCLIFailed     = "stackfork: guest API pair failed. Do not use these two preparations again\n"
	pairCLISavedWarms = "both saved values verified on two visits in a warm session\n"
)

// TestStandalonePairSaveCLI saves a pair through the ordinary CLI without any
// client. It then loses the first readers and still reads both values. The second
// part stops two more saves beside a running guest. The test needs the guest
// inputs, but no Docker client or daemon. No message here includes a URL, a digest
// or a private path.
func TestStandalonePairSaveCLI(t *testing.T) {
	pair, prepared := newPairTrials(t)
	if t.Run("finished", func(t *testing.T) { checkSaved(t, pair, prepared) }) {
		t.Run("unfinished", func(t *testing.T) { checkUnfinished(t, pair, prepared) })
	}
}

// checkSaved leaves both preparations unused again.
func checkSaved(t *testing.T, pair [2]*idleTrial, prepared preparedPair) {
	t.Helper()
	first := pair[0]
	a, b := prepared.inputs[0], prepared.inputs[1]
	checkouts := [2]string{treeDigest(t, a.Root), treeDigest(t, b.Root)}
	copies := deadReopenCopies(t)
	saved := pairSavedFiles(t, pair)
	unchanged := func() {
		t.Helper()
		if !maps.Equal(saved, pairSavedFiles(t, pair)) || checkouts != [2]string{treeDigest(t, a.Root), treeDigest(t, b.Root)} {
			t.Fatal("a call changed the pair or a checkout")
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

	for _, bad := range [][2]PairInput{{a, a}, {{a.Root, b.State}, {b.Root, a.State}}} {
		first.refusePair(t, bad, "save")
	}
	for _, h := range pair {
		held := holdPairPort(t, h.port)
		first.refusePair(t, prepared.inputs, "save")
		if held.Close() != nil {
			t.Fatal("cannot release the held port")
		}
	}
	pin := first.pin
	first.pin = strings.Repeat("0", len(pin))
	first.refusePair(t, prepared.inputs, "save")
	first.pin = pin
	unchanged()
	if !prepared.unused() {
		t.Fatal("a refused save used a preparation")
	}
	t.Log("the CLI refused duplicate and crossed projects, each busy port and another helper digest, and changed nothing")

	// Any doubt from here on ends the test. The cleanup then keeps both states.
	for _, h := range pair {
		h.use = idleStarted
	}
	began := time.Now()
	p, r := first.launchPair(t, prepared.inputs, "save")
	select {
	case <-p.done:
	case <-time.After(pairURLLimit):
		t.Fatal("the save did not end in time")
	}
	first.succeeded(t, p)
	// The line is the whole output, so no URL came out.
	checkRest(t, r, pairCLISaved)
	t.Logf("the CLI saved both values without a visit in %s", time.Since(began).Round(time.Millisecond))
	checkPairJournal(t, prepared, 4)
	checkPairReceipt(t, prepared)
	if !holdsNames(prepared.path(0, pairState), pairJournal(false)...) {
		t.Fatal("the save left other files than a plain pair")
	}
	saved = pairSavedFiles(t, pair)
	unchanged()
	t.Log("both ports are closed, and the receipt matches the detached disk and two different values")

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
		return s
	}
	read := func(want string, mode ...string) {
		t.Helper()
		s := open(mode...)
		for _, url := range s.urls {
			url.visitOnce(t)
		}
		first.succeeded(t, s.p)
		checkRest(t, s.r, want)
		unchanged()
	}

	s := open("reopen")
	guest := s.launcher(t)
	interruptPair(t, s.p, pairCLINotReopened)
	checkRest(t, s.r, "")
	checkEnded(t, guest)
	unchanged()
	t.Log("an interrupt ended the first reader before a visit and changed nothing")

	s = open("reopen")
	guest = s.launcher(t)
	s.urls[0].visitOnce(t)
	s.lose(t)
	checkEnded(t, guest)
	unchanged()
	t.Log("the second reader lost its CLI after one visit and changed nothing")

	read(pairCLISavedWarms, "warm", "2")
	t.Log("a warm session verified both values of the same saved pair")
	read(pairCLIReopened, "reopen")
	t.Log("a reopen verified both values of the same saved pair")

	for _, inputs := range [][2]PairInput{prepared.inputs, {b, a}} {
		first.refusePair(t, inputs)
		first.refusePair(t, inputs, "idle")
		first.refusePair(t, inputs, "save")
	}
	unchanged()
	t.Log("the CLI refused every new trial in both orders and changed nothing")

	discardPair(t, pair, prepared, pairReceiptFile)
}

// checkUnfinished stops a save beside its running guest, once through the CLI and
// once by killing the CLI. Nobody may use what is left.
func checkUnfinished(t *testing.T, pair [2]*idleTrial, prepared preparedPair) {
	t.Helper()
	first := pair[0]
	for _, lost := range []bool{false, true} {
		awaitPairPorts(t, prepared)
		for _, h := range pair {
			h.use = idleStarted
		}
		p, r := first.launchPair(t, prepared.inputs, "save")
		helper, guest := awaitSaveGuest(t, p)
		dir := filepath.Dir(processProgram(helper))
		if filepath.Dir(dir) != "/private/tmp" || !strings.HasPrefix(filepath.Base(dir), "sf-pair-") {
			t.Fatal("unexpected helper of the CLI")
		}
		if lost {
			pairServeCLI{p: p, r: r, helper: helper}.lose(t)
		} else {
			interruptPair(t, p, pairCLIFailed)
			checkRest(t, r, "")
			checkEnded(t, helper)
		}
		checkEnded(t, guest)
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatal("the private helper copy is still there")
		}
		for i, h := range pair {
			if ports.Listening(h.port) {
				t.Fatal("a pair port is still open after the helper exited", i)
			}
		}

		// Both records are stopped, and still nothing confirms the values.
		journal := prepared.path(0, pairState)
		if !holdsNames(journal, pairClaimFile, "volume-00000001", "volume-00000002", pairDiskFile) {
			t.Fatal("an unfinished save left unexpected files")
		}
		store, err := recovery.OpenCommitted(journal)
		if err != nil {
			t.Fatal("cannot open the journal of an unfinished save")
		}
		for i := range prepared.apps {
			record, err := store.Load(recovery.Key{Project: prepared.owner(i), Volume: uint32(i + 1)})
			if err != nil || record.Phase != recovery.Stopped {
				t.Fatal("an unfinished save left a record that is not stopped", i, record.Phase)
			}
		}
		if store.Close() != nil {
			t.Fatal("cannot release the journal of an unfinished save")
		}
		left := pairSavedFiles(t, pair)
		for _, mode := range [][]string{{"save"}, nil, {"idle"}, {"reopen"}, {"verify"}, {"serve", "1"}, {"warm", "1"}} {
			first.refusePair(t, prepared.inputs, mode...)
		}
		if !maps.Equal(left, pairSavedFiles(t, pair)) {
			t.Fatal("a refused call changed an unfinished save")
		}
		discardPair(t, pair, prepared, "")
		if lost {
			t.Log("the helper of a killed CLI ended its guest, and every form refused the unfinished save")
		} else {
			t.Log("an interrupt ended the guest, and every form refused the unfinished save")
		}
	}
}

// discardPair removes the files of a trial whose processes have all exited. The
// shared cleanup then requires two unused preparations.
func discardPair(t *testing.T, pair [2]*idleTrial, prepared preparedPair, receipt string) {
	t.Helper()
	if err := removePairFiles(prepared, receipt); err != nil {
		t.Fatal(err)
	}
	if !prepared.unused() {
		t.Fatal("the pair left something behind")
	}
	for _, h := range pair {
		h.use = idleUnused
	}
}

// interruptPair requires a failure with only this message.
func interruptPair(t *testing.T, p *serveProcess, want string) {
	t.Helper()
	if p.cmd.Process.Signal(os.Interrupt) != nil {
		t.Fatal("cannot interrupt the CLI")
	}
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		t.Fatal("the interrupted CLI did not exit")
	}
	if p.cmd.ProcessState.ExitCode() != 1 || p.stderr.String() != want {
		t.Fatal("unexpected result of an interrupted call", p.cmd.ProcessState.ExitCode(), p.stderr.Len())
	}
}

// awaitSaveGuest returns the helper of a save or a verification and its launcher
// as soon as one runs. By then a save has claimed both preparations, and the helper
// has copied the disk.
func awaitSaveGuest(t *testing.T, p *serveProcess) (helper, guest int) {
	t.Helper()
	for limit := time.Now().Add(pairURLLimit); time.Now().Before(limit); time.Sleep(10 * time.Millisecond) {
		select {
		case <-p.done:
			t.Fatal("the call ended before its first guest", p.cmd.ProcessState.ExitCode())
		default:
		}
		for _, helper := range childProcesses(t, p.cmd.Process.Pid) {
			for _, child := range childProcesses(t, helper) {
				// The helper also runs cpio before each boot.
				if filepath.Base(processProgram(child)) == "launcher" {
					return helper, child
				}
			}
		}
	}
	t.Fatal("the call started no guest in time")
	return 0, 0
}

// processProgram returns the path of a running program, or an empty one.
func processProgram(pid int) string {
	out, err := exec.Command("/bin/ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// checkEnded requires that a process has exited, right after its owner did.
func checkEnded(t *testing.T, pid int) {
	t.Helper()
	if syscall.Kill(pid, 0) != syscall.ESRCH {
		t.Fatal("a process outlived its owner")
	}
}
