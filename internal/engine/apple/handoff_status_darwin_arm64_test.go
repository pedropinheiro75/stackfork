//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

const (
	// The CLI interrupts its helper after 70 seconds and kills it eight
	// seconds later. Leave it time to do that and remove its private copy.
	statusHandoffLimit = 90 * time.Second
	statusHandoffStop  = 15 * time.Second
)

// statusHandoff runs the build status guest through the built CLI. The
// handoff cases use the checkout that also has the Docker service, and only
// the shared case passes a record between them. The standalone test has a
// checkout without Docker. No message here includes the record,
// the URL, a digest or a private path. Unexpected output from the CLI is
// reported only by its size.
type statusHandoff struct {
	serveHelper
	cli, pin    string
	revision    string // the commit that the test compiled
	stateDir    os.FileInfo
	keepState   bool         // a killed CLI may still have a helper
	unconfirmed bool         // the standalone store has no confirmed result
	saved       storedStatus // the finished attempt, once the guest stored it
}

// newStatusHandoff puts the pinned status source in the checkout, compiles a
// fixed program from the same commit and builds the trusted bundle. A handoff
// calls it before Docker starts. It encodes no record and prepares no state.
func (c checkoutFixture) newStatusHandoff(t *testing.T) *statusHandoff {
	t.Helper()
	project, err := identity.ProjectName(c.root, "main")
	if err != nil {
		t.Fatal("cannot name the disposable project")
	}
	source, err := os.ReadFile("../composeplan/testdata/status/compose.yaml")
	if err != nil || digest(source) != statusCheckoutPin {
		t.Fatal("unexpected status source")
	}
	writeTrialFile(t, filepath.Join(c.root, "compose.yaml"), source)
	revision := c.commitBuild(t)
	kernel, err := filepath.EvalSymlinks(os.Getenv("STACKFORK_VM_INPUTS"))
	if err != nil {
		t.Fatal("set STACKFORK_VM_INPUTS to the verified kernel and module directory")
	}
	work := physicalTemp(t)
	bundle := filepath.Join(work, "bundle")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := buildStatusTrial(ctx, c.buildEnv, "../../../scripts/build-guest-trial.sh", "--status", bundle, os.Getenv("STACKFORK_VM_MKE2FS")); err != nil {
		t.Fatal(err)
	}
	// Take the digest from the fresh build, before anything else runs.
	helper, err := os.ReadFile(filepath.Join(bundle, "stackfork-guest"))
	if err != nil {
		t.Fatal("missing status helper")
	}
	h := &statusHandoff{
		serveHelper: serveHelper{
			statusTrial: statusTrial{root: c.root, project: project},
			work:        work, bundle: bundle, kernel: kernel,
		},
		cli: c.cli, pin: digest(helper), revision: revision,
	}
	if len(h.states(t)) != 0 {
		t.Fatal("disposable project already has guest state")
	}
	// This also covers a CLI that fails before it prints the directory.
	t.Cleanup(func() { h.removeStates(t) })
	return h
}

// commitBuild commits a fixed Go program next to the status source and returns
// the first 12 digits of the commit, but only if the program compiles. The
// compiler gets none of the caller's environment and writes outside the
// checkout. Nothing runs the program.
func (c checkoutFixture) commitBuild(t *testing.T) string {
	t.Helper()
	// The file errors hold private paths, so leave them out.
	if os.WriteFile(filepath.Join(c.root, "go.mod"), []byte("module example.invalid/build\n\ngo 1.26\n"), 0600) != nil {
		t.Fatal("cannot write the fixture module file")
	}
	if os.WriteFile(filepath.Join(c.root, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0600) != nil {
		t.Fatal("cannot write the fixture program")
	}
	c.runIn(t, c.root, "/usr/bin/git", "add", "compose.yaml", "go.mod", "main.go")
	c.runIn(t, c.root, "/usr/bin/git", "-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "commit", "-qm", "Add build fixture")

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	head, err := c.command(ctx, c.root, filepath.Dir(c.cli), "/usr/bin/git", "rev-parse", "--verify", "HEAD").Output()
	if err != nil || len(head) < 12 {
		t.Fatal("cannot read the fixture commit")
	}
	out := filepath.Join(c.dir, "build")
	if os.Mkdir(out, 0700) != nil {
		t.Fatal("cannot create the private build directory")
	}
	if os.Mkdir(filepath.Join(out, "tmp"), 0700) != nil {
		t.Fatal("cannot create the compiler's temporary directory")
	}
	build := fixtureCompiler(ctx, out, filepath.Join(out, "program"), ".")
	build.Dir = c.root
	if build.Run() != nil {
		t.Fatal("the fixture did not compile", build.ProcessState.ExitCode())
	}
	t.Log("committed and compiled the fixed build fixture")
	return string(head[:12])
}

// buildStatusTrial runs the build script in a process group of its own, and
// kills only that group when ctx ends. The output can name private paths, so
// it goes to the null device. Without a pipe, Wait needs only the script to
// exit, even if a compiler still has the output open. The status is -1 for a
// script that did not start or was killed. A nil env inherits the caller's.
func buildStatusTrial(ctx context.Context, env []string, script string, args ...string) error {
	cmd := exec.CommandContext(ctx, script, args...)
	cmd.Env = env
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
	// The files may be the only evidence of what the guest stored.
	if h.unconfirmed {
		t.Error("kept guest state without a confirmed store")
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

// encode sends the fields of the fixture build to the CLI and returns what it
// printed. The fields say passed because commitBuild requires a clean build.
func (h *statusHandoff) encode(t *testing.T) string {
	t.Helper()
	p, r := h.doctor(t, h.revision+" 1 passed\n", "--guest-status-record")
	h.succeeded(t, p)
	if err := r.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal("cannot limit the read of the encoded record")
	}
	record, err := readFixtureRecord(r, h.revision)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

// readFixtureRecord requires the record of a passed build 1 and then EOF. It
// spells out the expected bytes, so that a fault in the shared encoder cannot
// hide. The error gives only the size.
func readFixtureRecord(r io.Reader, revision string) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, buildstatus.RecordSize+1))
	if err != nil || string(data) != "0101"+revision+"00000001"+"00000000" {
		return "", fmt.Errorf("unexpected encoder output of %d bytes", len(data))
	}
	return string(data), nil
}

// TestStatusHandoffRecord needs no Docker, VM or CLI.
func TestStatusHandoffRecord(t *testing.T) {
	const revision, record = "1a2b3c4d5e6f", "01011a2b3c4d5e6f0000000100000000"
	if got, err := readFixtureRecord(strings.NewReader(record), revision); err != nil || got != record {
		t.Fatal("refused the expected record", err)
	}
	for name, output := range map[string]io.Reader{
		"empty":     strings.NewReader(""),
		"truncated": strings.NewReader(record[:31]),
		"newline":   strings.NewReader(record + "\n"),
		"uppercase": strings.NewReader(strings.ToUpper(record)),
		"version":   strings.NewReader("02" + record[2:]),
		"failed":    strings.NewReader("0102" + record[4:]),
		"revision":  strings.NewReader("0101" + "1a2b3c4d5e60" + record[16:]),
		"build":     strings.NewReader(record[:16] + "00000002" + record[24:]),
		"reserved":  strings.NewReader(record[:31] + "1"),
		"no EOF":    io.MultiReader(strings.NewReader(record), iotest.ErrReader(os.ErrDeadlineExceeded)),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := readFixtureRecord(output, revision)
			if err == nil || got != "" {
				t.Fatal("accepted unexpected encoder output")
			}
			if strings.Contains(strings.ToLower(err.Error()), revision[:11]) {
				t.Fatal("the error repeats the output")
			}
		})
	}
}

// guest runs one of the options that take the record and the bundle. The
// flags go directly after the option.
func (h *statusHandoff) guest(t *testing.T, option string, flags ...string) (*serveProcess, *os.File) {
	t.Helper()
	args := append([]string{option}, flags...)
	return h.doctor(t, h.entry, append(args, h.root, h.base, h.bundle, h.pin, h.kernel)...)
}

// prepare creates the only guest state of this project and identifies it for
// the cleanup.
func (h *statusHandoff) prepare(t *testing.T) {
	t.Helper()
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
}

// create stores the entry. Call it once, because an attempt with an unknown
// outcome must not be repeated.
func (h *statusHandoff) create(t *testing.T) {
	t.Helper()
	p, r := h.guest(t, "--guest-status-create")
	h.succeeded(t, p)
	checkRest(t, r, statusStoredLine)
	h.saved = h.stored(t)
	t.Log("the guest stored the encoded record and read it back")
}

// served requires the exact last line of a session, a clean exit and the
// same saved files. Old connections can still block an exclusive bind, so
// require only that nobody listens on the port.
func (h *statusHandoff) served(t *testing.T, p *serveProcess, r *os.File, done string) {
	t.Helper()
	h.succeeded(t, p)
	checkRest(t, r, done)
	if ports.Listening(h.port) {
		t.Fatal("guest port still open after the CLI exited")
	}
	h.unchanged(t)
}

// verify makes one read without the port. The saved files must match before
// and after it.
func (h *statusHandoff) verify(t *testing.T) {
	t.Helper()
	h.unchanged(t)
	p, r := h.guest(t, "--guest-status-read")
	h.succeeded(t, p)
	checkRest(t, r, statusVerifiedLine)
	h.unchanged(t)
}

// trial stores the supplied record in its own preparation and serves it
// twice. Docker is down and dockerPort is its saved allocation.
func (h *statusHandoff) trial(t *testing.T, dockerPort int, entry string) {
	h.entry = entry
	h.prepare(t)
	if h.port == dockerPort {
		t.Fatal("the guest got the port of the Docker service")
	}
	t.Log("prepared a separate guest state and port")
	h.create(t)

	p, r := h.guest(t, "--guest-status-serve")
	s := h.published(t, r)
	t.Log("the CLI published a private URL for the stored record")
	for visit := range statusVisits {
		h.visit(t, s, demandVerified)
		t.Logf("guest verification %d of %d succeeded", visit+1, statusVisits)
	}
	h.served(t, p, r, statusServedLine)
	t.Log("the CLI confirmed both verifications and left the stored record unchanged")
}

// again encodes the same fields once more and verifies the same preparation
// with that output. A one-shot read needs no port, so the Docker service keeps
// running beside it.
func (h *statusHandoff) again(t *testing.T) {
	if h.saved == (storedStatus{}) {
		t.Fatal("no stored guest record to verify")
	}
	record := h.encode(t)
	if record != h.entry {
		t.Fatal("the CLI encoded the same build differently")
	}
	h.entry = record
	t.Log("the CLI encoded the same record after the Docker return")
	h.verify(t)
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
