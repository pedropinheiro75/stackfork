//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

const (
	idleCheckpointProof = "checkpoint-proof"

	// The first wake is generation 3, so the second session sleeps at 4.
	idleCheckpointSleep = 4

	// A session prints this line only if it still has time for an extra read.
	warmLine = "warm\n"

	// Every trial failure has this message, with or without a checkpoint.
	idleCheckpointFailed = "stackfork: guest API idle trial failed. Do not repeat its requests. Wait for any helper and launcher to exit. If you have a complete checkpoint line, send only its code on stdin to doctor --guest-checkpoint verify. Without that line, the trial cannot be resumed\n"
)

// idleCheckpointFlags ask the idle trial to exit after two renewed sessions.
var idleCheckpointFlags = []string{"--read-url", "--checkpoint-after", "2"}

// TestStandaloneCheckpointCLI writes one value through the ordinary CLI's idle
// trial and reads it in two renewed sessions on the same private URL. The CLI
// then exits with a checkpoint. A later CLI verifies it and reads the value
// once on a new URL. Six other preparations cover an interrupt before the
// checkpoint, one after it, a receipt that nobody reads, a reader that closes
// before the receipt, an explicit finish and three sessions with warm reads. It
// needs the guest inputs, but no Docker client or daemon.
func TestStandaloneCheckpointCLI(t *testing.T) {
	// This one needs no guest. Start none if the test cannot read its output.
	if !t.Run("output sequences", testCheckpointOutput) {
		t.FailNow()
	}
	inputs, formatter := os.Getenv("STACKFORK_VM_INPUTS"), os.Getenv("STACKFORK_VM_MKE2FS")
	if !filepath.IsAbs(inputs) || !filepath.IsAbs(formatter) {
		t.Fatal("set STACKFORK_VM_INPUTS and STACKFORK_VM_MKE2FS to absolute paths")
	}
	h := newIdleTrial(t, inputs, formatter)
	before := treeDigest(t, h.root)
	h.onFreshState(t, "interrupt before the checkpoint", testCheckpointInterrupt)
	h.onFreshState(t, "interrupt after the checkpoint", testCheckpointLateInterrupt)
	h.onFreshState(t, "full pipe at the checkpoint", testCheckpointFullPipe)
	h.onFreshState(t, "closed reader at the checkpoint", testCheckpointClosedReader)
	h.onFreshState(t, "explicit finish at the checkpoint", testCheckpointFinish)
	h.onFreshState(t, "three sessions with warm reads", testCheckpointSessions)

	h.prepare(t)
	for _, args := range [][]string{
		{"repeat", "-checkpoint-after", "2"},
		{"repeat", "-auto-idle", "-checkpoint-after", "2"},
		{"repeat", "-read-url", "-checkpoint-after", "2"},
		{"repeat", "-auto-idle", "-read-url", "-checkpoint-after", "1"},
		{"repeat", "-auto-idle", "-read-url", "-checkpoint-after", "4294967296"},
		{"repeat", "-auto-idle", "-read-url", "-checkpoint-after", "2", "-checkpoint-after", "2"},
		{"repeat", "-auto-idle", "-read-url", "-checkpoint-after", "2", "-recoverable"},
		{"cycle", "-checkpoint-after", "2"},
	} {
		h.refuseFlags(t, args...)
	}
	t.Log("prepared a disposable guest state, and the helper refused other uses of a checkpoint")

	// Any doubt from here on ends the test. The cleanup then keeps the state.
	h.use = idleStarted
	p, r := h.guest(t, "--guest-idle", idleCheckpointFlags...)
	reads, earlier := h.renewedSleep(t, r)
	h.renewedRead(t, reads, "next-4")
	t.Log("a second session on the same URL returned the original value")

	// Only a warm line may come before the receipt, and nothing after it. It is
	// printed only after the cleanup.
	h.succeeded(t, p)
	code := readCheckpoint(t, r)
	saved := h.checkpointed(t, idleCheckpointSleep, reads.value)
	if saved == earlier {
		t.Fatal("the second session did not update the disk")
	}
	files := savedFiles(t, h.base)
	t.Log("the CLI printed a receipt as its last line, detached the disk and released the journal and its port")

	wrong := "0" + code[1:]
	if wrong == code {
		wrong = "1" + code[1:]
	}
	h.refuseCheckpoint(t, wrong, "verify", "resume", "cancel")
	h.settled(t, idleCheckpointSleep, recovery.Sleeping, files)
	t.Log("the CLI refused a wrong code and changed nothing")

	h.verifyCheckpoint(t, idleCheckpointSleep, code, files)
	h.resumeOnce(t, idleCheckpointSleep, code, reads, saved)
	if h.prepared.current(h.root, h.base) != nil || treeDigest(t, h.root) != before {
		t.Fatal("the checkout or its preparation changed")
	}
}

// testCheckpointInterrupt interrupts the CLI while the guest sleeps between the
// two sessions. The trial must save a stop and leave no checkpoint.
func testCheckpointInterrupt(t *testing.T, h *idleTrial) {
	p, r := h.guest(t, "--guest-idle", idleCheckpointFlags...)
	_, saved := h.renewedSleep(t, r)
	if p.cmd.Process.Signal(os.Interrupt) != nil {
		t.Fatal("cannot interrupt the CLI")
	}
	p.wait(t, 1, idleCheckpointFailed)
	checkRest(t, r, "")
	h.spentCheckpoint(t)
	// The helper had already armed the next generation.
	if got := h.ended(t); got != idleCheckpointSleep {
		t.Fatal("unexpected generation of the saved stop", got)
	}
	if h.detached(t) != saved || h.prepared.current(h.root, h.base) != nil {
		t.Fatal("the interrupt changed the disk or its preparation")
	}
	t.Log("the interrupted CLI failed, saved a stop and kept no checkpoint")
}

// testCheckpointLateInterrupt interrupts the CLI after the helper has saved the
// checkpoint and while it waits for room to print the receipt. The CLI must
// fail, but the receipt must still come out and work.
func testCheckpointLateInterrupt(t *testing.T, h *idleTrial) {
	o, value := h.blockCheckpoint(t)
	h.awaitUnlocked(t, o, restOutputLimit)
	if o.p.cmd.Process.Signal(os.Interrupt) != nil {
		t.Fatal("cannot interrupt the CLI")
	}
	// Give the signal time to reach the helper before there is room. It must
	// not end the wait of three seconds.
	if o.exited(500 * time.Millisecond) {
		t.Fatal("the interrupt ended the CLI before it printed the receipt")
	}
	o.takeFilled(t, o.filled)
	o.p.wait(t, 1, idleCheckpointFailed)
	if o.w.Close() != nil {
		t.Fatal("cannot close the output of the CLI")
	}
	code := readCheckpoint(t, o.r)
	saved := h.checkpointed(t, idleCheckpointSleep, value)
	t.Log("the interrupted CLI failed, but still printed the receipt of the saved checkpoint")
	h.verifyCheckpoint(t, idleCheckpointSleep, code, savedFiles(t, h.base))
	h.cancelCheckpoint(t, code, saved)
}

// testCheckpointFullPipe leaves no room for the receipt. The CLI must fail in
// time and keep the checkpoint as it is.
func testCheckpointFullPipe(t *testing.T, h *idleTrial) {
	o, value := h.blockCheckpoint(t)
	began := time.Now()
	// From here on only the receipt is left to print.
	h.awaitUnlocked(t, o, restOutputLimit)
	files := savedFiles(t, h.base)
	if !o.exited(restOutputLimit) {
		h.abandon(t, o, "the helper did not give up its receipt on a full pipe")
	}
	if elapsed := time.Since(began); elapsed < serveOutputLimit-time.Second {
		t.Fatal("the helper did not wait for its output", elapsed)
	}
	o.p.wait(t, 1, idleCheckpointFailed)
	o.unprinted(t)
	saved := h.checkpointed(t, idleCheckpointSleep, value)
	h.settled(t, idleCheckpointSleep, recovery.Sleeping, files)
	t.Log("the CLI failed without a receipt and left the checkpoint unchanged")
	h.retireUnprinted(t, value, saved, files)
}

// testCheckpointClosedReader closes the only reader while the receipt has no
// room. The checkpoint is complete by then. The CLI must fail before the time
// limit of the receipt could end it, and keep the checkpoint as it is.
func testCheckpointClosedReader(t *testing.T, h *idleTrial) {
	o, value := h.blockSession(t)
	// The guest must still idle, so the helper holds the journal now. Watch the
	// lock from here on. After the sleep is saved it can be too late to see it.
	held := h.awaitUnlocked(t, o, idleURLLimit+restOutputLimit)
	h.await(t, o, idleURLLimit, idleCheckpointSleep, recovery.Sleeping, "the second session did not sleep")
	if held.IsZero() {
		h.abandon(t, o, "the test never saw the journal locked, so it cannot time the exit")
	}
	// The helper closes its port just after the journal. Once the time limit of
	// the receipt can have passed, the exit proves nothing, so wait no longer.
	for until := held.Add(serveOutputLimit); ports.Listening(h.port); {
		if time.Now().After(until) || o.exited(10*time.Millisecond) {
			h.abandon(t, o, "the helper did not close its port in time before its receipt")
		}
	}
	saved := h.checkpointed(t, idleCheckpointSleep, value)
	files := savedFiles(t, h.base)
	if o.exited(10 * time.Millisecond) {
		t.Fatal("the CLI exited before the test closed its reader")
	}
	if o.r.Close() != nil {
		t.Fatal("cannot close the reader of the CLI")
	}
	if !o.exited(restOutputLimit) {
		h.abandon(t, o, "the CLI did not exit after its reader closed")
	}
	elapsed := time.Since(held)
	o.p.wait(t, 1, idleCheckpointFailed)
	// The limit of the receipt starts after held, so it cannot cause an exit
	// before this. A later exit proves nothing, for example on a busy Mac.
	if elapsed >= serveOutputLimit {
		t.Fatal("cannot tell the closed reader from the time limit of the receipt", elapsed)
	}
	h.settled(t, idleCheckpointSleep, recovery.Sleeping, files)
	t.Log("the CLI failed on a closed reader before its time limit and left the checkpoint unchanged")
	h.retireUnprinted(t, value, saved, files)
}

// testCheckpointFinish ends the second session with an explicit finish, where a
// renewal would save the checkpoint. The CLI must succeed, print only a stop and
// leave no checkpoint.
func testCheckpointFinish(t *testing.T, h *idleTrial) {
	p, r := h.guest(t, "--guest-idle", idleCheckpointFlags...)
	reads, earlier := h.renewedSleep(t, r)
	reads.preference = finishPreference
	reads.read(t.Context(), t, "next-4")
	h.stopped(t, p, r)
	h.spentCheckpoint(t)
	if h.detached(t) == earlier {
		t.Fatal("the second session did not update the disk")
	}
	if h.prepared.current(h.root, h.base) != nil {
		t.Fatal("the checkout or its preparation changed")
	}
	t.Log("the CLI confirmed an explicit finish with only a stop and kept no checkpoint")
}

// testCheckpointSessions renews three sessions on one URL and takes two warm
// reads in each. The guest must sleep once per session, so that no warm read
// counts as a session. The checkpoint must then work like the one after two.
func testCheckpointSessions(t *testing.T, h *idleTrial) {
	// The first wake is generation 3, so the third session sleeps at 5.
	const last = 5
	p, r := h.guest(t, "--guest-idle", "--read-url", "--checkpoint-after", "3")
	value, shared, first := h.writeAndSleep(t, r)
	write, read := h.tokens[0], h.tokens[1]
	reads := h.reader(shared, value)
	h.offered(t, reads, 2, "first", first, "warm", "next-4")

	disks := []recovery.Disk{first}
	stale := []string{"final", "warm"}
	turn := "first"
	for generation := uint64(3); ; generation++ {
		h.renewedRead(t, reads, turn)
		stale = append(stale, turn)
		// A warm turn expires after one second. Do nothing slow before its read.
		for n := 1; n <= 2; n++ {
			warm := fmt.Sprintf("warm-%d-%d", generation, n)
			reads.wait(t.Context(), t, warm)
			// A late request for the turn before must not use this one.
			reads.refuse(t.Context(), t, 409, "", stale[len(stale)-1])
			reads.read(t.Context(), t, warm)
			stale = append(stale, warm)
		}
		if generation == last {
			break
		}

		// An early checkpoint would come in place of the second line.
		h.event(t, r, "warm")
		h.event(t, r, "sleeping")
		saved := h.asleep(t, generation, shared, write, read)
		if slices.Contains(disks, saved) {
			t.Fatal("a session did not update the disk")
		}
		disks = append(disks, saved)
		turn = fmt.Sprintf("next-%d", generation+1)
		// Even with a renewal, a used turn must not start the next session.
		reads.preference = continuationPreference
		h.offered(t, reads, generation, turn, saved, stale...)
		reads.preference = ""
		// The right turn without a choice must not start it either.
		reads.refuse(t.Context(), t, 409, "", turn)
		reads.wait(t.Context(), t, turn)
		t.Logf("the session at generation %d returned the original value three times and slept", generation)
	}

	h.succeeded(t, p)
	code := readCheckpoint(t, r)
	saved := h.checkpointed(t, last, value)
	if slices.Contains(disks, saved) {
		t.Fatal("the last session did not update the disk")
	}
	h.verifyCheckpoint(t, last, code, savedFiles(t, h.base))
	h.resumeOnce(t, last, code, reads, saved)
	if h.prepared.current(h.root, h.base) != nil {
		t.Fatal("the checkout or its preparation changed")
	}
	t.Log("three renewed sessions with two warm reads each kept one checkpoint, and it resumed once")
}

// blockCheckpoint runs both sessions with a pipe that has no room for the
// receipt. It returns the saved value once the guest sleeps after the second
// session.
func (h *idleTrial) blockCheckpoint(t *testing.T) (*idleOutput, string) {
	t.Helper()
	o, value := h.blockSession(t)
	h.await(t, o, idleURLLimit, idleCheckpointSleep, recovery.Sleeping, "the second session did not sleep")
	return o, value
}

// blockSession is blockCheckpoint without the last sleep. It returns right after
// the reply to next-4, while the guest still has to idle.
func (h *idleTrial) blockSession(t *testing.T) (*idleOutput, string) {
	t.Helper()
	o := h.hold(t, false, idleCheckpointFlags...)
	reads, _ := h.renewedSleep(t, o.r)
	// The guest sleeps, so the helper prints nothing before the next read. Fill
	// the pipe now, because a session gives no such guarantee once it runs.
	o.fillExcept(t, len(warmLine))
	h.renewedRead(t, reads, "next-4")
	return o, reads.value
}

// fillExcept leaves room for exactly this many bytes. A pipe takes a line of up
// to PIPE_BUF bytes, 512 on macOS, as a whole or not at all. So a warm line can
// still come out, but no part of a receipt, with or without a warm line. Call it
// only while the helper has nothing to print, like fill.
func (o *idleOutput) fillExcept(t *testing.T, room int) {
	t.Helper()
	o.fill(t)
	o.takeFilled(t, room)
}

// takeFilled reads this many bytes that fill has added, and nothing after them.
func (o *idleOutput) takeFilled(t *testing.T, size int) {
	t.Helper()
	if o.r.SetReadDeadline(time.Now().Add(10*time.Second)) != nil {
		t.Fatal("cannot limit the read of the full pipe")
	}
	data := make([]byte, size)
	if n, err := io.ReadFull(o.r, data); err != nil || !bytes.Equal(data, make([]byte, size)) {
		t.Fatal("unexpected content of the full pipe", n)
	}
	o.filled -= size
}

// unprinted requires that at most a warm line came out after fillExcept. Call it
// after the CLI has exited.
func (o *idleOutput) unprinted(t *testing.T) {
	t.Helper()
	if o.w.Close() != nil {
		t.Fatal("cannot close the output of the CLI")
	}
	o.takeFilled(t, o.filled)
	data, err := io.ReadAll(io.LimitReader(o.r, statusOutputLimit))
	if err != nil || len(data) != 0 && string(data) != warmLine {
		t.Fatal("the helper wrote to a full pipe", len(data))
	}
}

// awaitUnlocked returns once the helper has released the journal. If the second
// session slept, the checkpoint is saved by then, and an interrupt can no longer
// withdraw it. The result is a time just before the test last saw the lock, so
// the helper cannot have tried to print the receipt before it. It is zero if the
// test never saw the lock.
func (h *idleTrial) awaitUnlocked(t *testing.T, o *idleOutput, limit time.Duration) (held time.Time) {
	t.Helper()
	for until := time.Now().Add(limit); ; {
		now := time.Now()
		store, err := recovery.OpenCommitted(h.journal)
		if err == nil {
			if store.Close() != nil {
				t.Fatal("cannot release the guest journal")
			}
			return held
		}
		if errors.Is(err, syscall.EWOULDBLOCK) {
			held = now
		}
		if time.Now().After(until) || o.exited(10*time.Millisecond) {
			h.abandon(t, o, "the helper did not release the journal before its receipt")
		}
	}
}

// retireUnprinted verifies and cancels a checkpoint whose receipt never came out.
// Only the test can work out the code, because it knows the saved value.
func (h *idleTrial) retireUnprinted(t *testing.T, value string, saved recovery.Disk, files map[string]string) {
	t.Helper()
	disk := &cycleDisk{path: filepath.Join(h.journal, idleDisk), file: h.disk, expected: saved}
	code, err := boundReceipt(h.journal, h.prepared.manifestHash, disk, digest([]byte(value)), idleCheckpointSleep)
	if err != nil {
		t.Fatal("cannot work out the receipt of the saved checkpoint")
	}
	h.verifyCheckpoint(t, idleCheckpointSleep, code, files)
	h.cancelCheckpoint(t, code, saved)
}

// verifyCheckpoint requires that the CLI accepts the receipt of this sleeping
// generation and changes none of these files.
func (h *idleTrial) verifyCheckpoint(t *testing.T, generation uint64, code string, files map[string]string) {
	t.Helper()
	h.entry = code + "\n"
	p, r := h.guest(t, "--guest-checkpoint", "verify")
	h.succeeded(t, p)
	checkRest(t, r, "checkpoint verified\n")
	h.settled(t, generation, recovery.Sleeping, files)
	t.Log("the CLI verified the receipt and changed nothing")
}

// resumeOnce resumes the checkpoint of this sleeping generation through the CLI
// and reads the original value once on a new URL. It then requires a stop and
// that the used receipt no longer works. Only then may the cleanup remove the
// state.
func (h *idleTrial) resumeOnce(t *testing.T, generation uint64, code string, reads *trialReader, saved recovery.Disk) {
	t.Helper()
	// The earlier URLs include the shared one.
	stale := h.tokens
	p, r := h.launch(t, recoveryLimit, code+"\n", h.cli,
		"doctor", "--guest-checkpoint", "resume", h.root, h.base, h.bundle, h.pin, h.kernel)
	fresh := h.nextWithin(t, r, recoveryURLLimit)
	if reads.seen[fresh] {
		t.Fatal("the new URL repeats the challenge of an earlier read")
	}
	h.spentCheckpoint(t)
	if h.asleep(t, generation, fresh, stale...) != saved {
		t.Fatal("the resume changed the disk before its read")
	}
	h.request(t, "GET", fresh, idleReply("200 OK", "api:"+fresh+":"+reads.value))
	t.Log("the CLI resumed on the saved port, refused the earlier URLs and returned the original value on a new URL")

	h.succeeded(t, p)
	checkRest(t, r, "stopped\n")
	if ports.Listening(h.port) {
		t.Fatal("guest port still open after the CLI exited")
	}
	checkIdleRecord(t, h.journal, generation+1, recovery.Stopped)
	if h.detached(t) == saved {
		t.Fatal("the resumed read did not update the disk")
	}
	t.Log("the CLI stopped the guest, released the journal and closed its port")

	// An accepted replay could start another guest. Until every action has
	// refused, the cleanup must not rely on the stop above.
	files := savedFiles(t, h.base)
	h.refuseCheckpoint(t, code, "verify", "resume", "cancel")
	h.settled(t, generation+1, recovery.Stopped, files)
	h.spentCheckpoint(t)
	h.use = idleStopped
	t.Log("the CLI refused the used receipt and changed nothing")
}

// cancelCheckpoint retires an unused checkpoint through the CLI and requires
// that its receipt no longer works. Only then may the cleanup remove the state.
func (h *idleTrial) cancelCheckpoint(t *testing.T, code string, saved recovery.Disk) {
	t.Helper()
	h.entry = code + "\n"
	p, r := h.guest(t, "--guest-checkpoint", "cancel")
	h.succeeded(t, p)
	checkRest(t, r, "stopped\n")
	h.spentCheckpoint(t)
	files := savedFiles(t, h.base)
	h.refuseCheckpoint(t, code, "verify", "resume", "cancel")
	h.settled(t, idleCheckpointSleep, recovery.Stopped, files)
	if h.detached(t) != saved || h.prepared.current(h.root, h.base) != nil {
		t.Fatal("the cancellation changed the disk or its preparation")
	}
	h.use = idleStopped
	t.Log("a cancellation saved the stop, and the CLI refused the receipt afterward")
}

// renewedSleep writes the value of a new trial, reads it once in a renewed
// session and lets the guest sleep again. It returns with the second session on
// offer and the disk of that sleep.
func (h *idleTrial) renewedSleep(t *testing.T, r *os.File) (*trialReader, recovery.Disk) {
	t.Helper()
	value, shared, first := h.writeAndSleep(t, r)
	write, read := h.tokens[0], h.tokens[1]
	reads := h.reader(shared, value)
	h.offered(t, reads, 2, "first", first, "warm", "next-4")
	h.renewedRead(t, reads, "first")
	if r.SetReadDeadline(time.Now().Add(idleURLLimit)) != nil {
		t.Fatal("cannot limit the wait for the second sleep")
	}
	if err := readSleeping(r); err != nil {
		t.Fatal(err)
	}
	saved := h.asleep(t, 3, shared, write, read)
	if saved == first {
		t.Fatal("the first session did not update the disk")
	}
	h.offered(t, reads, 3, "next-4", saved, "first", "warm", "warm-3-1", "final")
	// A session needs an explicit choice. Without one the turn stays available.
	reads.refuse(t.Context(), t, 409, "", "next-4")
	reads.wait(t.Context(), t, "next-4")
	t.Log("the first session returned the original value, and refused requests left the sleeping disk unchanged")
	return reads, saved
}

// renewedRead takes one cold turn and renews the session. It requires the
// acknowledgement, the original value and a new challenge. The caller reads the
// output, because a warm line does not always follow.
func (h *idleTrial) renewedRead(t *testing.T, reads *trialReader, turn string) {
	t.Helper()
	reads.preference = continuationPreference
	reads.read(t.Context(), t, turn)
	reads.preference = ""
}

// readSleeping requires the end of a session, which is at most one warm line and
// then sleeping. It takes only the bytes of these lines.
func readSleeping(r io.Reader) error {
	const want = "sleeping\n"
	line := make([]byte, len(want))
	// The warm line is shorter, so this never reads past the first line.
	head := line[:len(warmLine)]
	n, err := io.ReadFull(r, head)
	if err == nil && string(head) == warmLine {
		n, err = io.ReadFull(r, line)
	} else if err == nil {
		n, err = io.ReadFull(r, line[len(head):])
	}
	if err != nil || string(line) != want {
		return errors.New("the CLI did not print the end of a session, last read " + strconv.Itoa(n))
	}
	return nil
}

// checkpointCode requires the whole output after the last read, which is at most
// one warm line and then one receipt line.
func checkpointCode(output string) (string, bool) {
	code, ok := strings.CutPrefix(strings.TrimPrefix(output, warmLine), "checkpoint ")
	code, ended := strings.CutSuffix(code, "\n")
	if !ok || !ended || len(code) != 64 || strings.Trim(code, "0123456789abcdef") != "" {
		return "", false
	}
	return code, true
}

// readCheckpoint reads the receipt up to the end of the output. Call it after
// the CLI has exited. A failure reports only the size.
func readCheckpoint(t *testing.T, r *os.File) string {
	t.Helper()
	if r.SetReadDeadline(time.Now().Add(10*time.Second)) != nil {
		t.Fatal("cannot limit the wait for the checkpoint")
	}
	data, err := io.ReadAll(io.LimitReader(r, statusOutputLimit))
	code, ok := checkpointCode(string(data))
	if err != nil || !ok {
		t.Fatal("unexpected output in place of a checkpoint", len(data))
	}
	return code
}

// checkpointed requires a retained checkpoint of this value without an owner: a
// closed port, an unlocked journal asleep at this generation, a detached disk
// and a complete private proof.
func (h *idleTrial) checkpointed(t *testing.T, generation uint64, value string) recovery.Disk {
	t.Helper()
	if ports.Listening(h.port) {
		t.Fatal("guest port still open after the CLI exited")
	}
	checkIdleRecord(t, h.journal, generation, recovery.Sleeping)
	path := filepath.Join(h.journal, idleCheckpointProof)
	proof, err := boundedFile(path, true, 64)
	if err != nil || string(proof) != digest([]byte(value)) {
		t.Fatal("the saved proof does not match the original value")
	}
	info, err := os.Lstat(path)
	if err != nil || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		t.Fatal("the saved proof has another link")
	}
	if !holdsOnly(h.journal, idleCheckpointProof, idleRecord, idleDisk) {
		t.Fatal("the journal has missing, unexpected or unreadable files")
	}
	return h.detached(t)
}

// refuseCheckpoint sends the code to each action. Each one must print only the
// fixed message and exit with status 1.
func (h *idleTrial) refuseCheckpoint(t *testing.T, code string, actions ...string) {
	t.Helper()
	h.entry = code + "\n"
	for _, action := range actions {
		p, r := h.guest(t, "--guest-checkpoint", action)
		p.wait(t, 1, "stackfork: guest API checkpoint failed\n")
		checkRest(t, r, "")
	}
}

// spentCheckpoint requires that no proof can authorize a resume.
func (h *idleTrial) spentCheckpoint(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(h.journal, idleCheckpointProof)); !os.IsNotExist(err) {
		t.Fatal("cannot confirm that the trial has no checkpoint proof")
	}
}

// testCheckpointOutput needs no Docker, VM, CLI or guest inputs. The session
// code of the helper runs on a fake clock, once with and once without time for
// an extra read. The rest of each output and the receipt are synthetic. The
// pipes are real, and no case depends on how fast it runs.
func testCheckpointOutput(t *testing.T) {
	want := strings.Repeat("0a", 32)
	receipt := "checkpoint " + want + "\n"
	for _, c := range []struct {
		name  string
		left  time.Duration // for the session after its cold reply
		lines string
	}{
		{"with a warm line", 8 * time.Second, warmLine},
		{"without a warm line", 4 * time.Second, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			lines := sessionOutput(t, c.left)
			if lines != c.lines {
				t.Fatal("unexpected output of the session", len(lines))
			}

			r, w := servePipe(t)
			if !offerLine(t, w, lines+"sleeping\nnext") || w.Close() != nil {
				t.Fatal("cannot write the end of the first session")
			}
			if err := readSleeping(r); err != nil {
				t.Fatal(err)
			}
			checkRest(t, r, "next")

			// The first pipe is emptied in time, and the second one is not.
			for _, emptied := range []bool{true, false} {
				o := &idleOutput{}
				o.r, o.w = servePipe(t)
				o.fillExcept(t, len(warmLine))
				if !offerLine(t, o.w, lines) {
					t.Fatal("no room for the warm line")
				}
				if offerLine(t, o.w, receipt) {
					t.Fatal("the receipt found room in a full pipe")
				}
				if !emptied {
					o.unprinted(t)
					continue
				}
				o.takeFilled(t, o.filled)
				if !offerLine(t, o.w, receipt) || o.w.Close() != nil {
					t.Fatal("cannot write the receipt to the emptied pipe")
				}
				if readCheckpoint(t, o.r) != want {
					t.Fatal("read another code than the one in the receipt")
				}
			}
		})
	}

	t.Run("other output", func(t *testing.T) {
		for i, output := range []string{
			"", "warm\n", "warm\nwarm\nsleeping\n", "sleeping", "Sleeping\n", "warmsleeping\n",
			"stopped\n", "warm\nstopped\n", receipt, warmLine + receipt,
		} {
			if readSleeping(strings.NewReader(output)) == nil {
				t.Error("accepted another end of a session", i)
			}
		}
		for i, output := range []string{
			"", "warm\n", "stopped\n", "warm\nstopped\n", "checkpoint \n", want + "\n",
			"warm\nwarm\n" + receipt, "sleeping\n" + receipt, "warm" + receipt, "\n" + receipt,
			receipt + "warm\n", receipt + "stopped\n", receipt + "\n", receipt + receipt, receipt + "x",
			strings.TrimSuffix(receipt, "\n"), "checkpoint " + want[1:] + "\n", "checkpoint 0" + want + "\n",
			strings.ToUpper(receipt), "checkpoint " + strings.ToUpper(want) + "\n",
		} {
			if _, ok := checkpointCode(output); ok {
				t.Error("accepted another end of the output", i)
			}
		}
	})
}

// sessionOutput returns what the session code prints after a renewed cold reply
// if it has this much time left and nobody takes an extra read.
func sessionOutput(t *testing.T, left time.Duration) string {
	t.Helper()
	var out strings.Builder
	synctest.Test(t, func(t *testing.T) {
		r := probeReads{warm: true, generation: 4, readPath: "shared", results: make(chan error, 1)}
		r.used[0].Store(true)
		r.session.Store(true)
		r.renew.Store(true)
		ctx, cancel := context.WithTimeout(t.Context(), left)
		defer cancel()
		if err := r.sessionReads(ctx, make(chan struct{}), &out); err != nil {
			t.Fatal("the session did not end on its own:", err)
		}
	})
	return out.String()
}

// offerLine writes the text only if the pipe has room for it right now. It fails
// if the pipe takes a part of it. The pipe blocks its writers again afterward.
func offerLine(t *testing.T, w *os.File, text string) bool {
	t.Helper()
	if text == "" {
		return true
	}
	fd := int(w.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	n, err := syscall.Write(fd, []byte(text))
	for err == syscall.EINTR {
		n, err = syscall.Write(fd, []byte(text))
	}
	if err := syscall.SetNonblock(fd, false); err != nil {
		t.Fatal(err)
	}
	if err == syscall.EAGAIN && n <= 0 {
		return false
	}
	if err != nil || n != len(text) {
		t.Fatal("the pipe took a part of the text", n, err)
	}
	return true
}
