//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/ports"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// Each URL can need a VM boot or a shutdown first. The whole CLI process has
// its own limit in doctor.
const idleURLLimit = 30 * time.Second

// The files that the idle trial adds to the prepared project directory.
const (
	idleJournal = "guest-cycle"
	idleRecord  = "volume-00000001"
	idleDisk    = "volume.img"
)

// idleLeftovers tells where to look, without naming a private path.
const idleLeftovers = "look for sf-guest-* and sf-probe-* in /private/tmp"

// idleUse says how far the only idle trial of a preparation got. The cleanup
// expects different files for an unused preparation and a confirmed stop.
type idleUse uint8

const (
	idleUnused  idleUse = iota // the test did not start the idle trial
	idleStarted                // the guest may still use its disk
	idleStopped                // the test confirmed the final stop
)

// The complete replies of the API trial, written out so that any extra detail
// fails.
var idleMissing = idleReply("404 Not Found", "")

func idleReply(status, body string) string {
	return fmt.Sprintf("HTTP/1.1 %s\r\nCache-Control: no-store\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", status, len(body), body)
}

// TestStandaloneIdleCLI writes one value through the ordinary CLI's idle trial
// and reads it after each of two automatic shutdowns. It needs the guest
// inputs, but no Docker client or daemon. Only the pinned API runs in the VM.
func TestStandaloneIdleCLI(t *testing.T) {
	inputs, formatter := os.Getenv("STACKFORK_VM_INPUTS"), os.Getenv("STACKFORK_VM_MKE2FS")
	if !filepath.IsAbs(inputs) || !filepath.IsAbs(formatter) {
		t.Fatal("set STACKFORK_VM_INPUTS and STACKFORK_VM_MKE2FS to absolute paths")
	}
	h := newIdleTrial(t, inputs, formatter)
	before := treeDigest(t, h.root)
	h.checkFullPipes(t, oneUseURLPipes)
	h.prepare(t)
	t.Log("prepared and checked a disposable guest state")

	// Any doubt from here on ends the test. The cleanup then keeps the state.
	h.use = idleStarted
	p, r := h.guest(t, "--guest-idle")
	value, first, replied := h.writeAndWake(t, r)

	// Nobody visits the warm URL, so the guest must sleep on its own.
	h.next(t, r)
	stale := h.tokens
	again := h.next(t, r)
	if time.Since(replied) < time.Second {
		t.Fatal("the guest did not wait for a quiet second before the second sleep")
	}
	// Each boot saves its generation on the disk. An equal digest would mean
	// that the comparisons in asleep cannot see a write.
	if h.asleep(t, 3, again, stale...) == first {
		t.Fatal("the first wake did not update the disk")
	}
	t.Log("the second idle shutdown needed no visit to the warm URL")
	h.request(t, "GET", again, idleReply("200 OK", "api:"+again+":"+value))
	t.Log("the second wake returned the original value")

	h.stopped(t, p, r)
	t.Log("the CLI stopped the guest, released the journal and closed its port")
	if h.prepared.current(h.root, h.base) != nil || treeDigest(t, h.root) != before {
		t.Fatal("the checkout or its preparation changed")
	}
}

// idleTrial runs the API guest through the built CLI. It reuses the process
// handling of statusHandoff, but has its own preparation and cleanup, because
// the status checks refuse an API state. No message here includes a URL, a
// saved value, a digest or a private path.
type idleTrial struct {
	statusHandoff
	use      idleUse
	prepared preparedAPI
	disk     os.FileInfo
	tokens   []string
}

// newIdleTrial commits the pinned API source on main and builds the ordinary
// CLI and the trusted API bundle.
func newIdleTrial(t *testing.T, inputs, formatter string) *idleTrial {
	t.Helper()
	// Check the inputs first, because the builds take much longer.
	kernel, err := filepath.EvalSymlinks(inputs)
	if err != nil {
		t.Fatal("set STACKFORK_VM_INPUTS to the verified kernel and module directory")
	}
	if info, err := os.Stat(formatter); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0100 == 0 {
		t.Fatal("set STACKFORK_VM_MKE2FS to the trusted mke2fs executable")
	}
	source, err := os.ReadFile("../composeplan/testdata/compose.yaml")
	if err != nil || digest(source) != checkoutPin {
		t.Fatal("unexpected API source")
	}
	c := newLocalCheckout(t, nil)
	writeTrialFile(t, filepath.Join(c.root, "compose.yaml"), source)
	c.runIn(t, c.root, "/usr/bin/git", "add", "compose.yaml")
	c.runIn(t, c.root, "/usr/bin/git", "-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "commit", "-qm", "Add API fixture")
	project, err := identity.ProjectName(c.root, "main")
	if err != nil {
		t.Fatal("cannot name the disposable project")
	}

	work := physicalTemp(t)
	bundle := filepath.Join(work, "bundle")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	// Without --status the script builds the API bundle.
	if err := buildStatusTrial(ctx, c.buildEnv, "../../../scripts/build-guest-trial.sh", bundle, formatter); err != nil {
		t.Fatal("cannot build the API bundle:", err)
	}
	// Take the digest from the fresh build, before anything else runs.
	helper, err := os.ReadFile(filepath.Join(bundle, "stackfork-guest"))
	if err != nil {
		t.Fatal("missing API helper")
	}
	h := &idleTrial{statusHandoff: statusHandoff{
		serveHelper: serveHelper{
			statusTrial: statusTrial{root: c.root, project: project},
			work:        work, bundle: bundle, kernel: kernel,
		},
		cli: c.cli, pin: digest(helper),
	}}
	if len(h.states(t)) != 0 {
		t.Fatal("disposable project already has guest state")
	}
	// The cleanup of each CLI process runs first, so none is left by then.
	t.Cleanup(func() { h.removeState(t) })
	return h
}

// prepare creates the only guest state of this project, identifies it for the
// cleanup and lets the CLI check it.
func (h *idleTrial) prepare(t *testing.T) {
	t.Helper()
	p, r := h.doctor(t, "", "--guest-prepare", h.root)
	h.succeeded(t, p)
	states := h.states(t)
	if len(states) != 1 {
		t.Fatal("expected one new guest state directory", len(states))
	}
	checkRest(t, r, states[0]+"\n")
	info, err := os.Lstat(states[0])
	if err != nil || info.Mode() != os.ModeDir|0700 {
		t.Fatal("the guest state directory is not private")
	}
	h.prepared, err = readPrepared(h.root, states[0])
	if err != nil {
		t.Fatal("the CLI prepared an invalid guest state")
	}
	h.base, h.stateDir, h.port = states[0], info, h.prepared.manifest.Ports[0].Host
	h.journal = filepath.Join(h.base, h.project, idleJournal)

	p, r = h.doctor(t, "", "--guest-check", h.root, h.base)
	h.succeeded(t, p)
	checkRest(t, r, fmt.Sprintf("Prepared guest API at 127.0.0.1:%d. Startup was not checked.\n", h.port))
	if _, err := os.Lstat(h.journal); !os.IsNotExist(err) {
		t.Fatal("cannot confirm that the guest has no journal yet")
	}
}

// writeAndWake writes the value of a new idle trial, lets the guest sleep and
// wakes it once. It returns that value, the disk of the first sleep and the
// time of the wake reply. The caller must read the warm URL next.
func (h *idleTrial) writeAndWake(t *testing.T, r *os.File) (value string, saved recovery.Disk, replied time.Time) {
	t.Helper()
	value, wake, saved := h.writeAndSleep(t, r)
	h.request(t, "GET", wake, idleReply("200 OK", "api:"+wake+":"+value))
	replied = time.Now()
	t.Log("the first wake returned the original value")
	return value, saved, replied
}

// writeAndSleep writes the value of a new idle trial and lets the guest sleep.
// It returns that value, the unused wake URL and the disk of that sleep.
func (h *idleTrial) writeAndSleep(t *testing.T, r *os.File) (value, wake string, saved recovery.Disk) {
	t.Helper()
	write, read := h.next(t, r), h.next(t, r)
	h.live(t, 2, recovery.Ready)
	h.request(t, "GET", write, idleMissing)
	// The only accepted write of the test. Never send it again.
	h.request(t, "PUT", write, idleReply("200 OK", "api:"+write))
	h.request(t, "GET", read, idleReply("200 OK", "api:"+read))
	replied := time.Now()
	t.Log("the first boot refused a GET on the write URL, took one PUT and answered one GET")

	wake = h.next(t, r)
	if time.Since(replied) < time.Second {
		t.Fatal("the guest did not wait for a quiet second before the first sleep")
	}
	saved = h.asleep(t, 2, wake, write, read)
	t.Log("the first idle shutdown detached the disk, and refused requests left it unchanged")
	return write, wake, saved
}

// next reads one URL and returns its path.
func (h *idleTrial) next(t *testing.T, r *os.File) string {
	t.Helper()
	return h.nextWithin(t, r, idleURLLimit)
}

// nextWithin takes only the bytes of one line, because two lines can come at
// once.
func (h *idleTrial) nextWithin(t *testing.T, r *os.File, limit time.Duration) string {
	t.Helper()
	if r.SetReadDeadline(time.Now().Add(limit)) != nil {
		t.Fatal("cannot limit the wait for a URL")
	}
	origin := fmt.Sprintf("http://127.0.0.1:%d/", h.port)
	line := make([]byte, len(origin)+32+len("\n"))
	if n, err := io.ReadFull(r, line); err != nil {
		t.Fatal("the CLI published too few URLs", len(h.tokens), n)
	}
	token, ok := strings.CutPrefix(string(line), origin)
	token, ended := strings.CutSuffix(token, "\n")
	if !ok || !ended || strings.Trim(token, "0123456789abcdef") != "" {
		t.Fatal("unexpected publication after this many URLs", len(h.tokens))
	}
	if slices.Contains(h.tokens, token) {
		t.Fatal("the CLI published the same URL twice")
	}
	h.tokens = append(h.tokens, token)
	return token
}

// request sends one request on a new connection and requires the exact reply.
// It uses no proxy, follows no redirect and never tries again.
func (h *idleTrial) request(t *testing.T, method, token, want string) {
	t.Helper()
	host := fmt.Sprintf("127.0.0.1:%d", h.port)
	got, err := exchange(host, method+" /"+token+" HTTP/1.1\r\nHost: "+host+"\r\n\r\n")
	if err != nil || got != want {
		t.Fatal("unexpected reply to a request", method, len(got), err == nil)
	}
}

// asleep requires this sleeping generation and a detached disk. The wrong
// method on the wake URL and a GET on every earlier URL must change neither.
func (h *idleTrial) asleep(t *testing.T, generation uint64, wake string, stale ...string) recovery.Disk {
	t.Helper()
	h.live(t, generation, recovery.Sleeping)
	saved := h.detached(t)
	h.request(t, "PUT", wake, idleMissing)
	for _, token := range stale {
		h.request(t, "GET", token, idleMissing)
	}
	h.live(t, generation, recovery.Sleeping)
	if h.detached(t) != saved {
		t.Fatal("a refused request changed the sleeping disk")
	}
	return saved
}

// live checks a private copy of the record, because the helper holds the lock
// of the journal.
func (h *idleTrial) live(t *testing.T, generation uint64, phase recovery.Phase) {
	t.Helper()
	record, err := boundedFile(filepath.Join(h.journal, idleRecord), true, 128)
	if err != nil {
		t.Fatal("cannot read the guest record")
	}
	dir, err := os.MkdirTemp(h.work, "journal-")
	if err != nil {
		t.Fatal("cannot create a directory for the copied record")
	}
	writeTrialFile(t, filepath.Join(dir, idleRecord), record)
	checkIdleRecord(t, dir, generation, phase)
}

// checkIdleRecord takes the writer lock and refuses an unfinished update.
func checkIdleRecord(t *testing.T, dir string, generation uint64, phase recovery.Phase) {
	t.Helper()
	store, err := recovery.OpenCommitted(dir)
	if err != nil {
		t.Fatal("the guest journal is missing, locked or unfinished")
	}
	defer store.Close()
	want := recovery.Record{Key: recovery.Key{Project: [32]byte{1}, Volume: 1}, Generation: generation, Phase: phase}
	if got, err := store.Load(want.Key); err != nil || got != want {
		t.Fatal("unexpected guest generation or phase", got.Generation, got.Phase)
	}
}

// detached hashes the trial disk. It must be the same file every time, and no
// boot directory may still have a link to it.
func (h *idleTrial) detached(t *testing.T) recovery.Disk {
	t.Helper()
	path := filepath.Join(h.journal, idleDisk)
	info, err := os.Lstat(path)
	if err != nil || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		t.Fatal("the guest disk is missing or still belongs to a boot")
	}
	if h.disk == nil {
		h.disk = info
	} else if !os.SameFile(h.disk, info) {
		t.Fatal("the guest disk was replaced")
	}
	disk, err := recovery.InspectDisk(t.Context(), path)
	if err != nil || disk.Size != 32<<20 {
		t.Fatal("cannot verify the detached guest disk")
	}
	return disk
}

// stopped requires a clean exit, the exact last line, a closed port and the
// final record. Only then may the cleanup remove a state with a journal.
func (h *idleTrial) stopped(t *testing.T, p *serveProcess, r *os.File) {
	t.Helper()
	h.succeeded(t, p)
	checkRest(t, r, "stopped\n")
	if ports.Listening(h.port) {
		t.Fatal("guest port still open after the CLI exited")
	}
	checkIdleRecord(t, h.journal, 4, recovery.Stopped)
	h.detached(t)
	h.use = idleStopped
}

// removeState also runs if prepare failed before it printed its directory.
func (h *idleTrial) removeState(t *testing.T) {
	t.Helper()
	if err := h.discard(h.states(t)); err != nil {
		t.Error(err)
	}
}

// discard removes only the one private preparation of this checkout, and only
// with exactly the files of an unused preparation or of a confirmed stop. It
// keeps everything else, because a guest could still use the disk or the files
// could be evidence. Its errors never include a path.
func (h *idleTrial) discard(states []string) error {
	// The search skips a directory that it cannot read, so do not take an empty
	// result for a finished cleanup.
	if len(states) == 0 {
		return errors.New("found no guest state for this checkout, " + idleLeftovers)
	}
	if h.use == idleStarted || h.keepState {
		return errors.New("kept guest state without a confirmed stop, " + idleLeftovers)
	}
	if len(states) != 1 {
		return fmt.Errorf("kept %d guest state directories with uncertain ownership", len(states))
	}
	base := states[0]
	info, err := os.Lstat(base)
	if err != nil || h.base != "" && (base != h.base || !os.SameFile(info, h.stateDir)) {
		return errors.New("kept a replaced guest state directory")
	}
	p, err := readPrepared(h.root, base)
	if err != nil || h.base != "" && p.manifestHash != h.prepared.manifestHash {
		return errors.New("kept guest state that no longer matches the checkout")
	}

	project := filepath.Join(base, h.project)
	files := []string{"compose.json", "manifest.json"}
	var remove []string
	expected := true
	if h.use == idleStopped {
		journal := filepath.Join(project, idleJournal)
		files = []string{"compose.json", idleJournal, "manifest.json"}
		expected = holdsOnly(journal, idleRecord, idleDisk)
		remove = []string{filepath.Join(journal, idleRecord), filepath.Join(journal, idleDisk), journal}
	}
	if !expected || !holdsOnly(project, files...) || !holdsOnly(base, h.project) {
		return errors.New("kept guest state with unexpected or unreadable files")
	}
	// Remove each name on its own. A file that appears only now then stays, and
	// its directory with it.
	remove = append(remove, filepath.Join(project, "compose.json"), filepath.Join(project, "manifest.json"), project, base)
	for _, path := range remove {
		if os.Remove(path) != nil {
			return errors.New("kept the rest of a guest state directory after a failed removal")
		}
	}
	return nil
}

// holdsOnly requires a private directory with exactly these sorted names.
func holdsOnly(dir string, names ...string) bool {
	if checkPrivateDir(dir) != nil {
		return false
	}
	entries, err := os.ReadDir(dir)
	return err == nil && slices.EqualFunc(entries, names, func(entry fs.DirEntry, name string) bool {
		return entry.Name() == name
	})
}

// TestStandaloneIdleCleanup needs no Docker, VM, CLI or guest inputs. All its
// files are synthetic and stay in the test's own temporary directories.
func TestStandaloneIdleCleanup(t *testing.T) {
	source, err := os.ReadFile("../composeplan/testdata/compose.yaml")
	if err != nil || digest(source) != checkoutPin {
		t.Fatal("unexpected API source")
	}
	root := filepath.Join(physicalTemp(t), "checkout")
	if os.MkdirAll(filepath.Join(root, ".git"), 0700) != nil {
		t.Fatal("cannot create the synthetic checkout")
	}
	writeTrialFile(t, filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"))
	writeTrialFile(t, filepath.Join(root, "compose.yaml"), source)

	// With lost, prepare never printed its directory. The paths in extra and
	// locked are relative to the prepared project directory.
	for _, c := range []struct {
		name          string
		use           idleUse
		journal       bool
		lost, killed  bool
		extra, locked string
		removed       bool
	}{
		{name: "unused", removed: true},
		{name: "unused, path not printed", lost: true, removed: true},
		{name: "stopped", use: idleStopped, journal: true, removed: true},
		{name: "unexpected journal", journal: true},
		{name: "unexpected journal, path not printed", journal: true, lost: true},
		{name: "unrelated project file", extra: "notes"},
		{name: "unrelated project file, path not printed", extra: "notes", lost: true},
		{name: "unrelated state file", extra: "../notes"},
		{name: "unreadable project", locked: "."},
		{name: "killed CLI", killed: true},
		{name: "started without a journal", use: idleStarted},
		{name: "started", use: idleStarted, journal: true},
		{name: "stopped without a journal", use: idleStopped},
		{name: "stopped, unrelated journal file", use: idleStopped, journal: true, extra: idleJournal + "/notes"},
		{name: "stopped, leftover proof", use: idleStopped, journal: true, extra: idleJournal + "/" + recoveryProof},
		{name: "stopped, unreadable journal", use: idleStopped, journal: true, locked: idleJournal},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newIdleState(t, root)
			base, project := h.base, filepath.Join(h.base, h.project)
			h.use, h.keepState = c.use, c.killed
			if c.lost {
				h.base, h.stateDir, h.prepared = "", nil, preparedAPI{}
			}
			if c.journal {
				if os.Mkdir(filepath.Join(project, idleJournal), 0700) != nil {
					t.Fatal("cannot create the synthetic journal")
				}
				writeTrialFile(t, filepath.Join(project, idleJournal, idleRecord), []byte("synthetic record"))
				writeTrialFile(t, filepath.Join(project, idleJournal, idleDisk), []byte("synthetic disk"))
			}
			if c.extra != "" {
				writeTrialFile(t, filepath.Join(project, c.extra), []byte("unrelated"))
			}
			before := treeDigest(t, base)
			locked := filepath.Join(project, c.locked)
			if c.locked != "" && os.Chmod(locked, 0) != nil {
				t.Fatal("cannot make the synthetic directory unreadable")
			}
			err := h.discard([]string{base})
			if c.locked != "" && os.Chmod(locked, 0700) != nil {
				t.Fatal("cannot restore access to the synthetic directory")
			}
			if c.removed {
				if _, gone := os.Lstat(base); err != nil || !os.IsNotExist(gone) {
					t.Fatal("did not remove the expected files", err)
				}
				return
			}
			checkIdleStateKept(t, err, base, before)
		})
	}

	t.Run("uncertain directory", func(t *testing.T) {
		h := newIdleState(t, root)
		base := h.base
		before := treeDigest(t, base)
		for _, states := range [][]string{nil, {base, base}, {root}} {
			checkIdleStateKept(t, h.discard(states), base, before)
		}
		// The same path now leads to another directory than prepare created.
		if h.stateDir, err = os.Lstat(root); err != nil {
			t.Fatal("cannot identify the synthetic checkout")
		}
		checkIdleStateKept(t, h.discard([]string{base}), base, before)
	})
}

// checkIdleStateKept requires a refusal without the private path and unchanged files.
func checkIdleStateKept(t *testing.T, err error, base, before string) {
	t.Helper()
	if _, err := os.Lstat(base); err != nil {
		t.Fatal("removed guest state that must stay")
	}
	if err == nil || strings.Contains(err.Error(), base) {
		t.Fatal("expected a refusal without the private path")
	}
	if treeDigest(t, base) != before {
		t.Fatal("changed guest state that must stay")
	}
}

// newIdleState writes a valid API preparation to a temporary directory instead
// of /private/tmp. It tests no port and starts nothing.
func newIdleState(t *testing.T, root string) *idleTrial {
	t.Helper()
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		t.Fatal("cannot name the synthetic project")
	}
	model, err := composeplan.IsolateSample(root, project)
	if err != nil {
		t.Fatal("cannot render the synthetic preparation")
	}
	port := state.PortAlloc{Service: "api", Target: 18080, Host: ports.DefaultStart}
	compose.ApplyPortAllocations(model, map[compose.PortRef]int{{Service: port.Service, Target: port.Target}: port.Host})
	snapshot, err := json.Marshal(model)
	if err != nil {
		t.Fatal("cannot encode the synthetic preparation")
	}
	file := filepath.Join(root, "compose.yaml")
	manifest := state.Manifest{
		Project: project, Root: root, Branch: "main", Hostname: stableHost,
		Files: []string{file}, Inputs: map[string]string{file: checkoutPin},
		ConfigSHA256: digest(snapshot), Ports: []state.PortAlloc{port},
	}
	base := filepath.Join(physicalTemp(t), "state")
	if os.Mkdir(base, 0700) != nil || writeSampleState(base, manifest, snapshot, CheckPrepared) != nil {
		t.Fatal("cannot write the synthetic preparation")
	}

	h := &idleTrial{statusHandoff: statusHandoff{serveHelper: serveHelper{
		statusTrial: statusTrial{root: root, base: base, project: project},
	}}}
	if h.stateDir, err = os.Lstat(base); err != nil {
		t.Fatal("cannot identify the synthetic state directory")
	}
	if h.prepared, err = readPrepared(root, base); err != nil {
		t.Fatal("the synthetic preparation is not valid")
	}
	return h
}

// treeDigest covers the names, modes and contents of a small private tree,
// including the Git directory of the checkout.
func treeDigest(t *testing.T, root string) string {
	t.Helper()
	sum := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		fmt.Fprintf(sum, "%q %v\n", path, info.Mode())
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(sum, "%s\n", digest(data))
		return nil
	})
	if err != nil {
		t.Fatal("cannot read a private test directory")
	}
	return fmt.Sprintf("%x", sum.Sum(nil))
}
