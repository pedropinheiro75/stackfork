//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

const (
	// With a running VM the helper saves the stop as soon as it gives up a
	// line. Do not wait much longer, because a launcher that ends on its own
	// after 15 seconds leaves no saved stop.
	liveOutputLimit = serveOutputLimit + 3*time.Second

	// Between two boots, and before the last line, the helper first ends the
	// launcher and checks the disk. No VM is left when it prints.
	restOutputLimit = serveOutputLimit + 9*time.Second

	idleFailed = "stackfork: guest API idle trial failed\n"
)

// fullPipe is one line of the idle trial that finds no room in stdout.
type fullPipe struct {
	name string
	// block starts the trial and returns once the helper is at this line or
	// is about to print it.
	block      func(t *testing.T, h *idleTrial) *idleOutput
	generation uint64        // of the saved stop
	limit      time.Duration // for giving up, counted from the end of block
	last       bool          // the stop is saved before the line
}

var oneUseURLPipes = []fullPipe{
	{
		name: "first URL", generation: 2, limit: liveOutputLimit,
		block: func(t *testing.T, h *idleTrial) *idleOutput { return h.blockFirstURL(t) },
	},
	{
		name: "wake URL", generation: 3, limit: restOutputLimit,
		block: func(t *testing.T, h *idleTrial) *idleOutput {
			o := h.hold(t, false)
			write, read := h.next(t, o.r), h.next(t, o.r)
			o.fill(t)
			h.request(t, "PUT", write, idleReply("200 OK", "api:"+write))
			h.request(t, "GET", read, idleReply("200 OK", "api:"+read))
			h.await(t, o, idleURLLimit, 2, recovery.Sleeping, "the guest did not sleep")
			return o
		},
	},
	{
		name: "last line", generation: 4, limit: restOutputLimit, last: true,
		block: func(t *testing.T, h *idleTrial) *idleOutput {
			o := h.hold(t, false)
			value, _, _ := h.writeAndWake(t, o.r)
			h.next(t, o.r) // the warm URL, which nobody visits
			wake := h.next(t, o.r)
			o.fill(t)
			h.request(t, "GET", wake, idleReply("200 OK", "api:"+wake+":"+value))
			h.await(t, o, idleURLLimit, 4, recovery.Stopped, "the last read saved no stop")
			return o
		},
	},
}

var sharedURLPipes = []fullPipe{
	{
		name: "first URL", generation: 2, limit: liveOutputLimit,
		block: func(t *testing.T, h *idleTrial) *idleOutput { return h.blockFirstURL(t, "--read-url") },
	},
	{
		name: "warm event", generation: 3, limit: liveOutputLimit,
		block: func(t *testing.T, h *idleTrial) *idleOutput {
			o := h.hold(t, false, "--read-url")
			value, shared, _ := h.writeAndSleep(t, o.r)
			reads := h.reader(shared, value)
			o.fill(t)
			reads.read(t.Context(), t, "first")
			// The helper offers this turn just before it prints the event.
			reads.wait(t.Context(), t, "warm")
			h.live(t, 3, recovery.Ready)
			return o
		},
	},
	{
		name: "last line", generation: 4, limit: restOutputLimit, last: true,
		block: func(t *testing.T, h *idleTrial) *idleOutput {
			o := h.hold(t, false, "--read-url")
			value, shared, _ := h.writeAndSleep(t, o.r)
			reads := h.reader(shared, value)
			reads.read(t.Context(), t, "first")
			h.event(t, o.r, "warm")
			h.event(t, o.r, "sleeping")
			o.fill(t)
			reads.read(t.Context(), t, "final")
			h.await(t, o, idleURLLimit, 4, recovery.Stopped, "the last read saved no stop")
			return o
		},
	},
}

// checkFullPipes runs each case on its own preparation of this checkout. Call
// it before the trial of h, because only one preparation may exist at a time.
func (h *idleTrial) checkFullPipes(t *testing.T, cases []fullPipe) {
	t.Helper()
	for _, c := range cases {
		t.Run("full pipe at "+c.name, func(t *testing.T) {
			trial := &idleTrial{statusHandoff: statusHandoff{
				serveHelper: serveHelper{
					statusTrial: statusTrial{root: h.root, project: h.project},
					work:        h.work, bundle: h.bundle, kernel: h.kernel,
				},
				cli: h.cli, pin: h.pin,
			}}
			if len(trial.states(t)) != 0 {
				t.Fatal("an earlier case left its guest state")
			}
			t.Cleanup(func() { trial.removeState(t) })
			trial.prepare(t)
			trial.use = idleStarted
			trial.checkFullPipe(t, c)
		})
	}
	if len(h.states(t)) != 0 {
		// It is not the state of h, so h must not remove it either.
		h.keepState = true
		t.Fatal("a full pipe case kept its guest state, " + idleLeftovers)
	}
}

// checkFullPipe requires that the helper gives up one line in time, saves a
// stop, releases everything and prints nothing more.
func (h *idleTrial) checkFullPipe(t *testing.T, c fullPipe) {
	t.Helper()
	const held = "the helper did not give up its line on a full pipe"
	o := c.block(t, h)
	began := time.Now()
	if !c.last {
		h.await(t, o, c.limit, c.generation, recovery.Stopped, held)
	} else if !o.exited(c.limit) {
		h.abandon(t, o, held)
	}
	elapsed := time.Since(began)
	if !o.exited(statusHandoffStop) {
		h.abandon(t, o, "the CLI did not exit after the saved stop")
	}

	if got := h.ended(t); got != c.generation {
		t.Fatal("unexpected generation of the saved stop", got)
	}
	// This tells a full pipe from an early refusal. The test can see the state
	// a little after the helper starts its line, so allow a second less.
	if elapsed < serveOutputLimit-time.Second {
		t.Fatal("the helper did not wait for its output", elapsed)
	}
	o.p.wait(t, 1, idleFailed)
	checkFilled(t, o.r, o.w, o.filled)
	if h.prepared.current(h.root, h.base) != nil {
		t.Fatal("the checkout or its preparation changed")
	}
}

// idleOutput is one CLI process and both ends of its stdout, so that the test
// can fill the pipe between two lines.
type idleOutput struct {
	p      *serveProcess
	r, w   *os.File
	filled int
	copies string // directory for private copies of the record
	drain  func()
}

// hold starts the idle trial through the CLI, like launch, but keeps the write
// end of its stdout. The helper inherits the same pipe.
func (h *idleTrial) hold(t *testing.T, full bool, flags ...string) *idleOutput {
	t.Helper()
	copies, err := os.MkdirTemp(h.work, "journal-")
	if err != nil {
		t.Fatal("cannot create a directory for the copied record")
	}
	r, w := servePipe(t)
	p := &serveProcess{done: make(chan struct{})}
	o := &idleOutput{p: p, r: r, w: w, copies: copies}
	// Discard everything from now on, so that no write can block again.
	o.drain = sync.OnceFunc(func() {
		_ = r.SetReadDeadline(time.Time{})
		go func() { _, _ = io.Copy(io.Discard, r) }()
	})
	if full {
		o.fill(t)
	} else if syscall.SetNonblock(int(w.Fd()), false) != nil {
		t.Fatal("cannot make the output of the CLI block")
	}

	args := append([]string{"doctor", "--guest-idle"}, flags...)
	args = append(args, h.root, h.base, h.bundle, h.pin, h.kernel)
	// The context of the test ends before its cleanup. The signal must come
	// after the drain below, so do not use that context.
	ctx, cancel := context.WithTimeout(context.Background(), statusHandoffLimit)
	p.cmd = exec.CommandContext(ctx, h.cli, args...)
	p.cmd.Dir, p.cmd.Env = h.work, []string{}
	p.cmd.Stdout, p.cmd.Stderr = w, &p.stderr
	// Without a WaitDelay, Wait never sends SIGKILL.
	p.cmd.Cancel = func() error { return p.cmd.Process.Signal(syscall.SIGTERM) }
	if p.cmd.Start() != nil {
		cancel()
		t.Fatal("the CLI did not start")
	}
	go func() {
		defer close(p.done)
		p.err = p.cmd.Wait()
	}()
	t.Cleanup(func() {
		o.drain()
		cancel()
		if !o.exited(statusHandoffStop) {
			h.keepState = true
			t.Error("left a process that did not stop, " + idleLeftovers)
		}
	})
	return o
}

// fill takes all room in the pipe. It changes the flags of the pipe for a
// moment, so call it only while the helper has nothing to print.
func (o *idleOutput) fill(t *testing.T) {
	t.Helper()
	o.filled = fillPipe(t, o.w)
}

func (o *idleOutput) exited(limit time.Duration) bool {
	select {
	case <-o.p.done:
		return true
	case <-time.After(limit):
		return false
	}
}

// blockFirstURL starts a trial on a pipe that is already full. The guest is
// ready just before the helper prints its first URL.
func (h *idleTrial) blockFirstURL(t *testing.T, flags ...string) *idleOutput {
	t.Helper()
	o := h.hold(t, true, flags...)
	h.await(t, o, idleURLLimit, 2, recovery.Ready, "the guest did not become ready")
	return o
}

// await returns once the helper has saved this generation and phase. After the
// limit, or if the CLI exits first, it fails with the reason.
func (h *idleTrial) await(t *testing.T, o *idleOutput, limit time.Duration, generation uint64, phase recovery.Phase, reason string) {
	t.Helper()
	expired := time.After(limit)
	for exited := false; !h.recorded(o.copies, generation, phase); {
		if exited {
			h.abandon(t, o, reason)
		}
		select {
		case <-o.p.done:
			// The state can change just before the exit. Look once more.
			exited = true
		case <-expired:
			h.abandon(t, o, reason)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// recorded compares a private copy of the record, like live. A record that is
// missing or that the helper replaces right now does not match.
func (h *idleTrial) recorded(dir string, generation uint64, phase recovery.Phase) bool {
	record, err := boundedFile(filepath.Join(h.journal, idleRecord), true, 128)
	if err != nil || os.WriteFile(filepath.Join(dir, idleRecord), record, 0600) != nil {
		return false
	}
	store, err := recovery.OpenCommitted(dir)
	if err != nil {
		return false
	}
	defer store.Close()
	want := recovery.Record{Key: recovery.Key{Project: [32]byte{1}, Volume: 1}, Generation: generation, Phase: phase}
	got, err := store.Load(want.Key)
	return err == nil && got == want
}

// abandon fails a case with a helper that can still wait for its output. Make
// room first and only then interrupt the CLI, so that the helper can stop its
// guest. If the stop is confirmed, the cleanup can remove the state.
func (h *idleTrial) abandon(t *testing.T, o *idleOutput, reason string) {
	t.Helper()
	o.drain()
	_ = o.p.cmd.Process.Signal(syscall.SIGTERM)
	if !o.exited(statusHandoffStop) {
		t.Fatal(reason + ", and the CLI did not stop")
	}
	t.Error(reason)
	h.ended(t)
	t.FailNow()
}

// ended requires a closed port, an unlocked journal with a saved stop and a
// disk without a boot. Call it after the CLI has exited. Only then may the
// cleanup remove the state. The result is the generation of the stop.
func (h *idleTrial) ended(t *testing.T) uint64 {
	t.Helper()
	if ports.Listening(h.port) {
		t.Fatal("guest port still open after the CLI exited")
	}
	store, err := recovery.OpenCommitted(h.journal)
	if err != nil {
		t.Fatal("the guest journal is missing, locked or unfinished")
	}
	defer store.Close()
	saved, err := store.Load(recovery.Key{Project: [32]byte{1}, Volume: 1})
	if err != nil || saved.Phase != recovery.Stopped {
		t.Fatal("the guest journal has no saved stop")
	}
	h.detached(t)
	h.use = idleStopped
	return saved.Generation
}
