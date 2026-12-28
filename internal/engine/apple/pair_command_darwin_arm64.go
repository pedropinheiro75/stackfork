package apple

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/identity"
)

var (
	// ErrPairRefused reports a call that used neither preparation.
	ErrPairRefused = errors.New("guest pair refused")

	// ErrPairAttempt reports a trial that may have used a preparation and
	// has no confirmed result. Never use either preparation again.
	ErrPairAttempt = errors.New("unconfirmed guest pair attempt")

	// ErrPairCleanup reports a verified pair whose private helper copy is
	// still on disk.
	ErrPairCleanup = errors.New("guest pair helper copy not removed")

	// ErrPairLeftover joins the error of a failed call whose private helper
	// copy is still on disk. It never confirms a value.
	ErrPairLeftover = errors.New("guest pair helper copy left after a failure")

	// ErrPairUnprinted reports a verified pair with no private copy left, but
	// without a confirmed write of the last line.
	ErrPairUnprinted = errors.New("guest pair result not printed")
)

const (
	// PairVerified is the last line of a successful trial.
	PairVerified = "both saved values verified after a cold restart"

	// PairIdleVerified is the last line of a successful idle trial.
	PairIdleVerified = "both saved values verified after an idle wake"

	// PairSaved is the only line of a successful save.
	PairSaved = "both saved values verified before the first visit"

	// PairReopened is the last line of a successful reopen of any trial. It is
	// also the only line of a successful verification.
	PairReopened = "both saved values verified on a private copy"

	// Each form is a command of its own, so that an older helper refuses it.
	pairVerb       = "pair-owned"
	pairIdleVerb   = "pair-idle-owned"
	pairSaveVerb   = "pair-save-owned"
	pairReopenVerb = "pair-reopen-owned"
	pairVerifyVerb = "pair-verify-owned"
	pairServeVerb  = "pair-serve-owned"
	pairWarmVerb   = "pair-warm-owned"

	// pairState is the name of the trial in both project directories. The
	// first one gets the journal and the second one a claim file.
	pairState = "guest-pair"

	// pairLimit covers the checks, every boot and every visit of one call.
	pairLimit = 90 * time.Second
)

// PairInput is one checkout and the state directory of its preparation.
type PairInput struct{ Root, State string }

// preparedPair is two different API preparations in the order of the guest's
// two volumes. Only readPair returns it.
type preparedPair struct {
	inputs [2]PairInput
	apps   [2]preparedAPI
}

// readPair checks both preparations and refuses two names for one project,
// one state directory or one port.
func readPair(inputs [2]PairInput) (preparedPair, error) {
	p := preparedPair{inputs: inputs}
	for i, in := range inputs {
		app, err := readPrepared(in.Root, in.State)
		if err != nil {
			return preparedPair{}, err
		}
		// On a case-insensitive volume another spelling opens the same files.
		// The files above were regular, so this never opens a named pipe.
		for _, path := range []string{in.Root, in.State} {
			resolved, err := identity.ResolvePath(path)
			if err != nil || resolved != path {
				return preparedPair{}, composeplan.ErrIdentity
			}
		}
		p.apps[i] = app
	}
	a, b := p.apps[0], p.apps[1]
	if a.manifest.Project == b.manifest.Project || a.manifestHash == b.manifestHash || p.port(0) == p.port(1) || !p.apart() {
		return preparedPair{}, composeplan.ErrIdentity
	}
	return p, nil
}

func (p preparedPair) port(i int) int { return p.apps[i].manifest.Ports[0].Host }

// owner is the project identity on the guest disk, the relay and the port.
func (p preparedPair) owner(i int) [32]byte {
	return sha256.Sum256([]byte(p.apps[i].manifest.Project))
}

func (p preparedPair) service(i int) forward.Service {
	return forward.Service{Project: p.owner(i), Slot: 1}
}

// path names a file in one prepared project directory.
func (p preparedPair) path(i int, name string) string {
	return filepath.Join(p.inputs[i].State, p.apps[i].manifest.Project, name)
}

// apart requires that no checkout, state directory or other directory is
// inside another one. It compares directory identities, not names.
func (p preparedPair) apart(others ...string) bool {
	dirs := append([]string{p.inputs[0].Root, p.inputs[0].State, p.inputs[1].Root, p.inputs[1].State}, others...)
	for i, dir := range dirs {
		for j, other := range dirs {
			if i != j && !outsidePreparation(dir, other, other) {
				return false
			}
		}
	}
	return true
}

// current refuses another valid preparation at the same paths too.
func (p preparedPair) current() error {
	got, err := readPair(p.inputs)
	if err != nil {
		return err
	}
	for i := range p.apps {
		if got.apps[i].manifestHash != p.apps[i].manifestHash {
			return composeplan.ErrIdentity
		}
	}
	return nil
}

// holds requires that both state directories have only the prepared files and
// the extra names. The files of any other trial make it fail.
func (p preparedPair) holds(extra ...string) bool {
	names := append([]string{"compose.json", "manifest.json"}, extra...)
	slices.Sort(names)
	for i, in := range p.inputs {
		if !holdsNames(in.State, p.apps[i].manifest.Project) || !holdsNames(p.path(i, ""), names...) {
			return false
		}
	}
	return true
}

// holdsNames expects sorted names, which is also the order of ReadDir.
func holdsNames(dir string, names ...string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && slices.EqualFunc(entries, names, func(entry os.DirEntry, name string) bool {
		return entry.Name() == name
	})
}

// unused reports whether both preparations are as they were before any trial.
func (p preparedPair) unused() bool { return p.current() == nil && p.holds() }

// RunPair asks a private copy of the pinned helper to run two prepared API
// samples in one guest, to restart it and to verify both saved values. The
// caller supplies the digest from a trusted build, independently of the
// checkouts and their state. The child makes every check again and owns the
// ports, journal, disk and VM. Each preparation gets one attempt.
//
// It writes both private URLs to out in one Write, first the one of the first
// checkout, and then waits for one visit to each in that order. It writes the
// last line only after the helper confirmed both values, exited and its copy
// was removed. The caller must trust out. The call gives up on a blocked write
// after three seconds, and the line can still come out later. To withdraw the
// URLs, end ctx and wait for the return.
//
// A nil error means that out got everything. ErrPairCleanup and
// ErrPairUnprinted mean that both values were verified. ErrPairRefused means
// that neither preparation was used. After ErrPairAttempt keep both of them
// only for inspection. The helper has exited in every case. If this process
// dies, the helper stops its guest and exits on its own.
func RunPair(ctx context.Context, inputs [2]PairInput, bundle string, pin [32]byte, boot string, out io.Writer) error {
	return newPairCommand(false).confirm(ctx, inputs, bundle, pin, boot, out)
}

// RunPairIdle is RunPair for ServePairIdle. It writes three URLs and waits for
// one visit to each in the printed order. The first and the third one belong
// to the first checkout.
func RunPairIdle(ctx context.Context, inputs [2]PairInput, bundle string, pin [32]byte, boot string, out io.Writer) error {
	return newPairCommand(true).confirm(ctx, inputs, bundle, pin, boot, out)
}

// RunPairSave is RunPair for ServePairSave. It writes no URL and waits for no
// visit. The only output is the last line, with the same conditions. A nil error
// means that a reopen, a serve or a warm session can read the pair later. If the
// result is lost, RunPairVerify can confirm that the pair is finished, but not that
// this call finished it.
func RunPairSave(ctx context.Context, inputs [2]PairInput, bundle string, pin [32]byte, boot string, out io.Writer) error {
	c := newPairCommand(false)
	c.save = true
	return c.confirm(ctx, inputs, bundle, pin, boot, out)
}

type pairCommand struct {
	idle               bool // selects ServePairIdle
	save               bool // selects ServePairSave, never together with another form
	reopen             bool // selects ServePairReopen, never together with idle
	verify             bool // with reopen, selects ServePairVerify, never together with turns
	turns              int  // with reopen, selects ServePairDemand for this many visits
	warm               bool // with turns, selects ServePairWarm in its place
	stage              func(bundle, dir string, pin [32]byte) error
	limit, stop, print time.Duration
}

func newPairCommand(idle bool) pairCommand {
	// Leave ten seconds beyond the helper's own deadline. Once interrupted, it
	// has to stop the launcher, detach the disk and close both ports.
	return pairCommand{idle: idle, stage: stagePair, limit: pairLimit + 10*time.Second, stop: 8 * time.Second, print: statusPrintLimit}
}

// verb is the only command of the helper that this call may start.
func (c pairCommand) verb() string {
	switch {
	case c.warm:
		return pairWarmVerb
	case c.turns != 0:
		return pairServeVerb
	case c.verify:
		return pairVerifyVerb
	case c.reopen:
		return pairReopenVerb
	case c.save:
		return pairSaveVerb
	case c.idle:
		return pairIdleVerb
	}
	return pairVerb
}

// verified is the last line of a successful call.
func (c pairCommand) verified() string {
	switch {
	case c.warm:
		return PairWarmed(c.turns)
	case c.turns != 0:
		return PairServed(c.turns)
	case c.reopen:
		return PairReopened
	case c.save:
		return PairSaved
	case c.idle:
		return PairIdleVerified
	}
	return PairVerified
}

// refused is the error of a call that changed nothing.
func (c pairCommand) refused() error {
	if c.reopen {
		return ErrPairNotReopened
	}
	return ErrPairRefused
}

// admit checks the preparations and returns the same check for later. A trial
// needs both of them unused. A reopen needs all files of one finished trial.
func (c pairCommand) admit(ctx context.Context, p preparedPair) (unchanged func() bool, ok bool) {
	if !c.reopen {
		return p.unused, p.holds()
	}
	source, err := openPairSource(ctx, p)
	// The helper needs the lock, so release it here.
	if err != nil || source.close() != nil {
		return nil, false
	}
	return source.unchanged, true
}

// ports lists the saved port of each URL in the printed order. A save and a
// verification print none.
func (c pairCommand) ports(p preparedPair) []int {
	if c.save || c.verify {
		return nil
	}
	ports := []int{p.port(0), p.port(1)}
	if c.idle {
		ports = append(ports, p.port(0))
	}
	return ports
}

// confirm runs the helper and then prints the last line. Only that line confirms a
// verification, so there an error never says that both values were verified.
func (c pairCommand) confirm(ctx context.Context, inputs [2]PairInput, bundle string, pin [32]byte, boot string, out io.Writer) error {
	err := c.run(ctx, inputs, bundle, pin, boot, out)
	if err == nil && printStatus(ctx, out, c.verified()+"\n", c.print) != nil {
		err = ErrPairUnprinted
	}
	if c.verify {
		switch {
		case errors.Is(err, ErrPairCleanup):
			return errors.Join(ErrPairNotReopened, ErrPairLeftover)
		case errors.Is(err, ErrPairUnprinted):
			return ErrPairNotReopened
		}
	}
	return err
}

func stagePair(bundle, dir string, pin [32]byte) error {
	if err := stageProbe(bundle, dir, pin); err != nil {
		return err
	}
	// The helper checks the template against its embedded digest.
	return copyProbeFile(bundle, dir, "blank.img", pin)
}

// run starts the helper at most once and never touches its journal.
func (c pairCommand) run(ctx context.Context, inputs [2]PairInput, bundle string, pin [32]byte, boot string, out io.Writer) (result error) {
	p, err := readPair(inputs)
	if err != nil || !p.apart(bundle, boot) {
		return c.refused()
	}
	unchanged, ok := c.admit(ctx, p)
	if !ok {
		return c.refused()
	}
	dir, err := os.MkdirTemp("/private/tmp", "sf-pair-")
	if err != nil {
		return errors.Join(c.refused(), err)
	}
	// This runs after the helper has been reaped.
	defer func() {
		if os.RemoveAll(dir) == nil {
			return
		}
		if result == nil {
			result = ErrPairCleanup
		} else {
			result = errors.Join(result, ErrPairLeftover)
		}
	}()
	if err := c.stage(bundle, dir, pin); err != nil {
		return errors.Join(c.refused(), err)
	}
	// Another valid preparation or trial must not replace what was checked.
	if !p.apart(bundle, boot, dir) || !unchanged() {
		return c.refused()
	}

	ctx, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	// Wait returns after the last call of publish, so changed needs no lock.
	changed := false
	publish := func(lines string) error {
		// The helper may have started from another valid snapshot. Withhold its
		// URLs, and remember that even if somebody restores the first one.
		if c.reopen && !unchanged() {
			changed = true
			return ErrPairChanged
		}
		return printStatus(ctx, out, lines, c.print)
	}
	output := newPairOutput(c.ports(p), c.verified(), publish, cancel)
	var stderr statusOutput
	args := []string{c.verb()}
	if c.turns != 0 {
		args = append(args, "-visits", strconv.Itoa(c.turns))
	}
	args = append(args, "-boot-inputs", boot, inputs[0].Root, inputs[0].State, inputs[1].Root, inputs[1].State)
	cmd := exec.CommandContext(ctx, filepath.Join(dir, probeCommand), args...)
	cmd.Dir, cmd.Env = dir, []string{}
	cmd.Stdout, cmd.Stderr = output, &stderr
	// The helper gets the read end as descriptor 3 and stops when it closes.
	// Nobody writes to it. Hold the write end until Wait returns.
	lifetime, owner, err := os.Pipe()
	if err != nil {
		return errors.Join(c.refused(), err)
	}
	defer owner.Close()
	defer lifetime.Close()
	cmd.ExtraFiles = []*os.File{lifetime}
	// A terminal interrupt must reach the helper once, through Cancel.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = c.stop
	// Start also refuses a context that has already ended.
	if err := cmd.Start(); err != nil {
		return errors.Join(c.refused(), err)
	}
	done := cmd.Wait() == nil && output.complete() && stderr.is("")
	if c.reopen {
		// The helper has exited. Not even its success covers another snapshot.
		if changed || !unchanged() {
			return ErrPairChanged
		}
		if !done {
			return ErrPairNotReopened
		}
		return nil
	}
	if done {
		return nil
	}
	// The helper has exited, and it claims both preparations before it creates
	// a disk or starts a guest. The files tell more than its messages, which
	// an older helper or a killed one does not have.
	if unchanged() {
		return ErrPairRefused
	}
	return ErrPairAttempt
}

// pairOutput checks the helper's stdout byte by byte and publishes all URL
// lines together. The first wrong byte or a failed publication stops the
// helper, because the call can no longer succeed. It keeps reading until the
// helper exits and stores no more than the only valid output. Without a port it
// publishes nothing and accepts only the last line.
type pairOutput struct {
	want    string // a question mark stands for one lowercase hex digit
	urls    int    // the length of all URL lines
	data    []byte
	publish func(lines string) error
	stop    func()
	failed  bool
}

func newPairOutput(ports []int, verified string, publish func(string) error, stop func()) *pairOutput {
	var urls strings.Builder
	for _, port := range ports {
		fmt.Fprintf(&urls, "http://127.0.0.1:%d/%s\n", port, strings.Repeat("?", statusPathDigits))
	}
	return &pairOutput{want: urls.String() + verified + "\n", urls: urls.Len(), publish: publish, stop: stop}
}

func (o *pairOutput) Write(p []byte) (int, error) {
	for _, b := range p {
		if o.failed {
			break
		}
		if !o.expects(b) {
			o.fail()
			break
		}
		o.data = append(o.data, b)
		if len(o.data) == o.urls && (o.repeated() || o.publish(string(o.data)) != nil) {
			o.fail()
		}
	}
	return len(p), nil
}

func (o *pairOutput) fail() {
	o.failed = true
	o.stop()
}

// expects reports whether b can be the next byte of the only valid output.
func (o *pairOutput) expects(b byte) bool {
	if len(o.data) == len(o.want) {
		return false
	}
	if want := o.want[len(o.data)]; want != '?' {
		return b == want
	}
	return '0' <= b && b <= '9' || 'a' <= b && b <= 'f'
}

// repeated reports one private path in two URLs. Call it with exactly the URL
// lines.
func (o *pairOutput) repeated() bool {
	var seen []string
	for line := range strings.Lines(string(o.data)) {
		line = strings.TrimSuffix(line, "\n")
		path := line[len(line)-statusPathDigits:]
		if slices.Contains(seen, path) {
			return true
		}
		seen = append(seen, path)
	}
	return false
}

// complete is safe to call once the helper's output has ended. The helper can
// exit with success before stop reaches it, so check failed too.
func (o *pairOutput) complete() bool { return !o.failed && len(o.data) == len(o.want) }
