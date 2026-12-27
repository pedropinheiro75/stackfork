//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

const (
	// The CLI interrupts its helper after 70 seconds and kills it eight
	// seconds later. Leave it time to do that and remove its private copy.
	statusHandoffLimit = 90 * time.Second
	statusHandoffStop  = 15 * time.Second
)

// statusHandoff runs the build status guest through the built CLI on the
// checkout that also has the Docker service. The two share only the source
// directory. Once the bundle is built, no message here includes the record,
// the URL, a digest or a private path. Unexpected output from the CLI is
// reported only by its size.
type statusHandoff struct {
	serveHelper
	cli, pin  string
	stateDir  os.FileInfo
	keepState bool         // a killed CLI may still have a helper
	saved     storedStatus // the finished attempt, once the guest stored it
}

// newStatusHandoff puts the pinned status source in the checkout and builds
// the trusted bundle. Call it before Docker starts. It prepares no state.
func (c liveCheckout) newStatusHandoff(t *testing.T) *statusHandoff {
	t.Helper()
	source, err := os.ReadFile("../composeplan/testdata/status/compose.yaml")
	if err != nil || digest(source) != statusCheckoutPin {
		t.Fatal("unexpected status source")
	}
	writeTrialFile(t, filepath.Join(c.root, "compose.yaml"), source)
	kernel, err := filepath.EvalSymlinks(os.Getenv("STACKFORK_VM_INPUTS"))
	if err != nil {
		t.Fatal("set STACKFORK_VM_INPUTS to the verified kernel and module directory")
	}
	work := physicalTemp(t)
	bundle := filepath.Join(work, "bundle")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := buildStatusTrial(ctx, "../../../scripts/build-guest-trial.sh", "--status", bundle, os.Getenv("STACKFORK_VM_MKE2FS")); err != nil {
		t.Fatal(err)
	}
	// Take the digest from the fresh build, before anything else runs.
	helper, err := os.ReadFile(filepath.Join(bundle, "stackfork-guest"))
	if err != nil {
		t.Fatal("missing status helper")
	}
	h := &statusHandoff{
		serveHelper: serveHelper{
			statusTrial: statusTrial{root: c.root, project: c.project},
			work:        work, bundle: bundle, kernel: kernel, entry: statusRecord,
		},
		cli: c.cli, pin: digest(helper),
	}
	if len(h.states(t)) != 0 {
		t.Fatal("disposable project already has guest state")
	}
	// This also covers a CLI that fails before it prints the directory.
	t.Cleanup(func() { h.removeStates(t) })
	return h
}

// buildStatusTrial runs the build script in a process group of its own, and
// kills only that group when ctx ends. The output can name private paths, so
// it goes to the null device. Without a pipe, Wait needs only the script to
// exit, even if a compiler still has the output open. The status is -1 for a
// script that did not start or was killed.
func buildStatusTrial(ctx context.Context, script string, args ...string) error {
	cmd := exec.CommandContext(ctx, script, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second // then kill the script itself
	if cmd.Run() != nil {
		return fmt.Errorf("status trial build failed with exit status %d", cmd.ProcessState.ExitCode())
	}
	return nil
}

// states lists the guest state directories of this disposable project. Its
// name includes a hash of the test's own checkout path.
func (h *statusHandoff) states(t *testing.T) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join("/private/tmp", "sf-guest-state-*", h.project))
	if err != nil {
		t.Fatal("cannot list the guest state")
	}
	for i, dir := range found {
		found[i] = filepath.Dir(dir)
	}
	return found
}

// Only remove one new, private preparation bound to this checkout. If
// prepare failed before printing its path, require the same manifest checks.
func (h *statusHandoff) removeStates(t *testing.T) {
	t.Helper()
	states := h.states(t)
	if len(states) == 0 {
		return
	}
	if len(states) != 1 || h.keepState {
		t.Error("kept guest state with uncertain ownership")
		return
	}
	base := states[0]
	info, err := os.Lstat(base)
	if err != nil || h.base != "" && (base != h.base || !os.SameFile(info, h.stateDir)) {
		t.Error("kept a replaced guest state directory")
		return
	}
	if _, err := readPreparedStatus(h.root, base); err != nil {
		t.Error("kept guest state that no longer matches the checkout")
		return
	}
	entries, err := os.ReadDir(base)
	if err != nil || len(entries) != 1 || entries[0].Name() != h.project || !entries[0].IsDir() {
		t.Error("kept a guest state directory with unexpected files")
		return
	}
	if os.RemoveAll(base) != nil {
		t.Error("guest state directory not removed")
	}
}

// doctor starts the built CLI once and returns the only reader of its
// stdout. The empty environment gives the CLI and its guest no Docker host,
// socket, configuration or executable search path.
func (h *statusHandoff) doctor(t *testing.T, stdin string, args ...string) (*serveProcess, *os.File) {
	t.Helper()
	r, w := servePipe(t)
	ctx, cancel := context.WithTimeout(t.Context(), statusHandoffLimit)
	p := &serveProcess{done: make(chan struct{})}
	p.cmd = exec.CommandContext(ctx, h.cli, append([]string{"doctor"}, args...)...)
	p.cmd.Dir, p.cmd.Env = h.work, []string{}
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = strings.NewReader(stdin), w, &p.stderr
	// Let an interrupted CLI stop its guest and remove its private copy.
	p.cmd.Cancel = func() error { return p.cmd.Process.Signal(syscall.SIGTERM) }
	p.cmd.WaitDelay = statusHandoffStop
	if err := p.cmd.Start(); err != nil {
		cancel()
		t.Fatal("the CLI did not start")
	}
	go func() {
		defer close(p.done)
		p.err = p.cmd.Wait()
	}()
	t.Cleanup(func() {
		cancel()
		<-p.done
		if status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGKILL {
			h.keepState = true
			t.Error("killed a CLI that did not stop, look for sf-status-* and sf-read-* in /private/tmp")
		}
	})
	if err := w.Close(); err != nil {
		t.Fatal("cannot close the CLI's output")
	}
	return p, r
}

// succeeded requires a clean exit and no diagnostics. The CLI reports success
// only after its helper has cleaned up. The shared wait looks for disk copies
// by process ID, but the CLI's ID is not the helper's.
func (h *statusHandoff) succeeded(t *testing.T, p *serveProcess) {
	t.Helper()
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		t.Fatal("the CLI did not exit")
	}
	if p.err != nil || !p.cmd.ProcessState.Success() || p.stderr.Len() != 0 {
		t.Fatal("the CLI did not succeed", p.cmd.ProcessState.ExitCode(), p.stderr.Len())
	}
}

// guest runs one of the options that take the record and the bundle.
func (h *statusHandoff) guest(t *testing.T, option string) (*serveProcess, *os.File) {
	t.Helper()
	return h.doctor(t, h.entry, option, h.root, h.base, h.bundle, h.pin, h.kernel)
}

// trial stores one record in a preparation of its own and serves it twice.
// The Docker service is down, and dockerPort is its saved allocation.
func (h *statusHandoff) trial(t *testing.T, dockerPort int) {
	p, r := h.doctor(t, "", "--guest-status-prepare", h.root)
	h.succeeded(t, p)
	states := h.states(t)
	if len(states) != 1 {
		t.Fatal("expected one new guest state directory", len(states))
	}
	checkRest(t, r, states[0]+"\n")
	port, err := CheckPreparedStatus(h.root, states[0])
	if err != nil {
		t.Fatal("the CLI prepared an invalid guest state")
	}
	if port == dockerPort {
		t.Fatal("the guest got the port of the Docker service")
	}
	h.stateDir, err = os.Lstat(states[0])
	if err != nil {
		t.Fatal("cannot identify the guest state directory")
	}
	h.base, h.port = states[0], port
	h.journal = filepath.Join(h.base, h.project, statusJournal)
	// The shared check prints the private path on an unexpected error.
	if _, err := os.Lstat(h.journal); !os.IsNotExist(err) {
		t.Fatal("cannot confirm that the guest has no journal yet")
	}
	t.Log("prepared a separate guest state and port")

	p, r = h.guest(t, "--guest-status-create")
	h.succeeded(t, p)
	checkRest(t, r, statusStoredLine)
	h.saved = h.stored(t)
	t.Log("the guest stored one synthetic record and read it back")

	p, r = h.guest(t, "--guest-status-serve")
	s := h.published(t, r)
	t.Log("the CLI published a private URL for the stored record")
	for visit := range statusVisits {
		h.visit(t, s, demandVerified)
		t.Logf("guest verification %d of %d succeeded", visit+1, statusVisits)
	}
	h.succeeded(t, p)
	checkRest(t, r, statusServedLine)
	// Old connections can still block an exclusive bind. Nothing below
	// needs this port again, so require only that nobody listens on it.
	if ports.Listening(h.port) {
		t.Fatal("guest port still open after the CLI exited")
	}
	h.unchanged(t)
	t.Log("the CLI confirmed both verifications and left the stored record unchanged")
}

// again verifies the same preparation once more. A one-shot read needs no
// port, so the Docker service keeps running beside it.
func (h *statusHandoff) again(t *testing.T) {
	if h.saved == (storedStatus{}) {
		t.Fatal("no stored guest record to verify")
	}
	h.unchanged(t)
	p, r := h.guest(t, "--guest-status-read")
	h.succeeded(t, p)
	checkRest(t, r, statusVerifiedLine)
	h.unchanged(t)
	t.Log("one more guest verification succeeded with the same preparation")
}

func (h *statusHandoff) unchanged(t *testing.T) {
	t.Helper()
	if h.stored(t) != h.saved {
		t.Fatal("the stored guest disk, journal or receipt changed")
	}
}

// stored identifies the detached disk, journal and receipt. It also requires
// the unchanged checkout and preparation, a stopped journal that nobody has
// locked, and no boot files. The errors can hold private paths, so leave
// them out. The shared checkStored fixture prints the receipt on a mismatch.
func (h *statusHandoff) stored(t *testing.T) storedStatus {
	t.Helper()
	p, err := readPreparedStatus(h.root, h.base)
	if err != nil {
		t.Fatal("the checkout no longer matches the guest preparation")
	}
	record, err := buildstatus.ParseRecord(h.entry)
	if err != nil {
		t.Fatal("invalid synthetic record")
	}
	session, err := newStatusSession("status:resume", p.owner(), record)
	if err != nil {
		t.Fatal("invalid guest identity")
	}
	store, err := recovery.OpenCommitted(h.journal)
	if err != nil {
		t.Fatal("the guest journal is missing, locked or unfinished")
	}
	defer store.Close()
	saved, err := p.inspectStored(t.Context(), store, h.journal, session, 32<<20)
	if err != nil {
		t.Fatal("the saved files do not match the guest record")
	}
	return saved
}
