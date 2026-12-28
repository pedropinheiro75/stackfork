//go:build enginevm && enginecli && enginehandoff

package apple

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

const (
	// The CLI interrupts its pair helper after 100 seconds and kills it eight
	// seconds later. Leave it time to do that and remove its private copy.
	pairCLILimit = 2 * time.Minute

	// Three boots and the checks come before the URLs.
	pairURLLimit = 90 * time.Second

	pairCLIRefused     = "stackfork: guest API pair refused, this call used neither preparation\n"
	pairCLINotReopened = "stackfork: guest API pair not reopened, this call changed neither preparation\n"
	pairCLINotVerified = "stackfork: guest API pair not verified, this call changed neither preparation. Repeat only verify\n"
	pairCLINotServed   = "stackfork: guest API pair not served, this call changed neither preparation\n"

	// Spelled out, so that a fault in the shared wording cannot hide.
	pairCLIVerified = "both saved values verified after a cold restart\n"
)

// TestStandalonePairCLI runs two prepared API samples in one guest through the
// ordinary CLI and reads both saved values after a cold restart. It needs the
// guest inputs, but no Docker client or daemon. No message here includes a
// URL, a digest or a private path.
func TestStandalonePairCLI(t *testing.T) {
	pair, prepared := newPairTrials(t)
	first, second := pair[0], pair[1]

	var checkouts [2]string
	for i, h := range pair {
		checkouts[i] = treeDigest(t, h.root)
	}
	unused := pairSavedFiles(t, pair)
	a, b := prepared.inputs[0], prepared.inputs[1]
	for _, bad := range [][2]PairInput{{a, a}, {{a.Root, b.State}, {b.Root, a.State}}, {a, {b.Root, a.State}}} {
		first.refusePair(t, bad)
	}
	for _, h := range pair {
		held := holdPairPort(t, h.port)
		first.refusePair(t, prepared.inputs)
		if held.Close() != nil {
			t.Fatal("cannot release the held port")
		}
	}
	if !maps.Equal(unused, pairSavedFiles(t, pair)) || !prepared.unused() {
		t.Fatal("a refused pair changed a preparation")
	}
	t.Log("the CLI refused duplicate and crossed projects and each busy port, and changed nothing")

	// Any doubt from here on ends the test. The cleanup then keeps both states.
	first.use, second.use = idleStarted, idleStarted
	began := time.Now()
	p, r := first.launchPair(t, prepared.inputs)
	urls := readPairURLs(t, r, prepared)
	t.Logf("the CLI published both private URLs after three boots in %s", time.Since(began).Round(time.Millisecond))
	refuseCrossed(t, urls)
	urls[1].quietly(t, demandBusy)
	urls[0].quietly(t, pairVerifiedReply)
	urls[0].quietly(t, demandBusy)
	t.Log("the first project verified its value, and crossed, early and repeated requests used no visit")
	urls[1].quietly(t, pairVerifiedReply)
	t.Log("the second project verified its value")
	first.succeeded(t, p)
	checkRest(t, r, pairCLIVerified)
	t.Logf("the CLI confirmed both values in %s", time.Since(began).Round(time.Millisecond))

	for i, h := range pair {
		if ports.Listening(h.port) {
			t.Fatal("a pair port is still open after the CLI exited", i)
		}
		if h.prepared.current(h.root, h.base) != nil || treeDigest(t, h.root) != checkouts[i] {
			t.Fatal("a checkout or its preparation changed", i)
		}
	}
	checkPairJournal(t, prepared, 4)
	checkPairReceipt(t, prepared)
	if _, err := os.Lstat(filepath.Join(prepared.path(0, pairState), pairIdleReceiptFile)); !os.IsNotExist(err) {
		t.Fatal("the trial left a receipt of the idle trial")
	}
	t.Log("both ports are closed, and the receipt matches the detached disk and two different values")

	used := pairSavedFiles(t, pair)
	first.refusePair(t, prepared.inputs)
	first.refusePair(t, [2]PairInput{b, a})
	if !maps.Equal(used, pairSavedFiles(t, pair)) {
		t.Fatal("a refused second trial changed the used pair")
	}
	t.Log("the CLI refused a second trial in both orders and changed nothing")

	// The guest has ended, so its files are no longer needed. The shared
	// cleanup then requires two unused preparations.
	if err := removePairFiles(prepared, pairReceiptFile); err != nil {
		t.Fatal(err)
	}
	first.use, second.use = idleUnused, idleUnused
}

// newPairTrials builds the CLI and the API bundle once and prepares two
// checkouts with different ports. It needs the guest inputs.
func newPairTrials(t *testing.T) (pair [2]*idleTrial, prepared preparedPair) {
	t.Helper()
	inputs, formatter := os.Getenv("STACKFORK_VM_INPUTS"), os.Getenv("STACKFORK_VM_MKE2FS")
	if !filepath.IsAbs(inputs) || !filepath.IsAbs(formatter) {
		t.Fatal("set STACKFORK_VM_INPUTS and STACKFORK_VM_MKE2FS to absolute paths")
	}
	first := newIdleTrial(t, inputs, formatter)
	second := first.peer(t)
	first.prepare(t)
	// Two project names can lead to one port. Only a busy one gives the next
	// preparation another.
	func() {
		held := holdPairPort(t, first.port)
		defer held.Close()
		second.prepare(t)
	}()
	prepared, err := readPair([2]PairInput{{first.root, first.base}, {second.root, second.base}})
	if err != nil {
		t.Fatal("the CLI prepared an invalid pair")
	}
	t.Log("prepared two checkouts with their own state directories and ports")
	return [2]*idleTrial{first, second}, prepared
}

// peer clones the committed sample to another checkout for the same CLI and
// bundle. The new trial prepares and removes its own state directory.
func (h *idleTrial) peer(t *testing.T) *idleTrial {
	t.Helper()
	root, home := filepath.Join(h.work, "peer"), filepath.Join(h.work, "peer-home")
	if os.Mkdir(home, 0700) != nil {
		t.Fatal("cannot create the private Git home")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	clone := exec.CommandContext(ctx, "/usr/bin/git", "clone", "--quiet", "--local", "--no-hardlinks", "--template=", "--branch", "main", h.root, root)
	clone.Dir = h.work
	clone.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"}
	if clone.Run() != nil {
		t.Fatal("cannot clone the second checkout")
	}
	project, err := identity.ProjectName(root, "main")
	if err != nil || project == h.project {
		t.Fatal("cannot name the second disposable project")
	}
	second := &idleTrial{statusHandoff: statusHandoff{
		serveHelper: serveHelper{
			statusTrial: statusTrial{root: root, project: project},
			work:        h.work, bundle: h.bundle, kernel: h.kernel,
		},
		cli: h.cli, pin: h.pin,
	}}
	if len(second.states(t)) != 0 {
		t.Fatal("second project already has guest state")
	}
	t.Cleanup(func() { second.removeState(t) })
	return second
}

// launchPair puts the words of mode before the first checkout.
func (h *idleTrial) launchPair(t *testing.T, inputs [2]PairInput, mode ...string) (*serveProcess, *os.File) {
	t.Helper()
	// A single trial can switch forms several times. Log only the known verb.
	form := "plain"
	if len(mode) > 0 {
		switch mode[0] {
		case "idle", "save", "reopen", "verify", "serve", "warm":
			form = mode[0]
		default:
			form = "unknown"
		}
	}
	t.Log("starting pair trial", form)
	args := append([]string{"doctor", "--guest-pair"}, mode...)
	args = append(args, inputs[0].Root, inputs[0].State, inputs[1].Root, inputs[1].State, h.bundle, h.pin, h.kernel)
	return h.launch(t, pairCLILimit, "", h.cli, args...)
}

// refusePair requires the fixed refusal of this form and no output.
func (h *idleTrial) refusePair(t *testing.T, inputs [2]PairInput, mode ...string) {
	t.Helper()
	want := pairCLIRefused
	if slices.Contains(mode, "reopen") {
		want = pairCLINotReopened
	} else if slices.Contains(mode, "verify") {
		want = pairCLINotVerified
	} else if slices.Contains(mode, "serve") || slices.Contains(mode, "warm") {
		want = pairCLINotServed
	}
	p, r := h.launchPair(t, inputs, mode...)
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		t.Fatal("the CLI did not refuse the pair in time")
	}
	if p.cmd.ProcessState.ExitCode() != 1 || p.stderr.String() != want {
		t.Fatal("unexpected result for a refused pair", p.cmd.ProcessState.ExitCode(), p.stderr.Len())
	}
	checkRest(t, r, "")
}

// readPairURLs takes only the bytes of the two URL lines.
func readPairURLs(t *testing.T, r *os.File, p preparedPair) [2]*statusServer {
	t.Helper()
	hosts := [2]string{pairHost(p.port(0)), pairHost(p.port(1))}
	return splitPairURLs(t, readPairLines(t, r, hosts[:]...), hosts)
}

// readPairLines takes exactly one URL line for each host.
func readPairLines(t *testing.T, r *os.File, hosts ...string) string {
	t.Helper()
	start := time.Now()
	if r.SetReadDeadline(start.Add(pairURLLimit)) != nil {
		t.Fatal("cannot limit the wait for the URLs")
	}
	size := 0
	for _, host := range hosts {
		size += len("http://"+host+"/") + statusPathDigits + len("\n")
	}
	lines, err := pairURLBytes(r, size)
	if err != nil {
		t.Fatal(err, "after", time.Since(start).Round(time.Millisecond))
	}
	return lines
}

// Neither partial URLs nor the path in a pipe error belong in the test log.
func pairURLBytes(r io.Reader, size int) (string, error) {
	lines := make([]byte, size)
	n, err := io.ReadFull(r, lines)
	if err == nil {
		return string(lines), nil
	}
	reason := "read failed"
	switch {
	case errors.Is(err, os.ErrDeadlineExceeded):
		reason = "deadline expired"
	case errors.Is(err, io.EOF):
		reason = "EOF"
	case errors.Is(err, io.ErrUnexpectedEOF):
		reason = "unexpected EOF"
	}
	return "", fmt.Errorf("pair URLs incomplete (%s, %d of %d bytes)", reason, n, size)
}

func TestStandalonePairOutput(t *testing.T) {
	for _, tc := range []struct{ name, data, want string }{
		{"empty", "", "pair URLs incomplete (EOF, 0 of 8 bytes)"},
		{"short", "private", "pair URLs incomplete (unexpected EOF, 7 of 8 bytes)"},
		{"deadline", "", "pair URLs incomplete (deadline expired, 0 of 8 bytes)"},
		{"closed", "", "pair URLs incomplete (read failed, 0 of 8 bytes)"},
		{"complete", "12345678!", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, w := servePipe(t)
			if _, err := w.WriteString(tc.data); err != nil {
				t.Fatal("cannot write test data")
			}
			var err error
			switch tc.name {
			case "deadline":
				err = r.SetReadDeadline(time.Now().Add(-time.Second))
			case "closed":
				err = r.Close()
			default:
				err = w.Close()
			}
			if err != nil {
				t.Fatal("cannot prepare test pipe")
			}
			got, err := pairURLBytes(r, 8)
			if tc.want != "" {
				if got != "" || err == nil || err.Error() != tc.want {
					t.Fatal("expected a redacted failure", tc.want)
				}
				return
			}
			if err != nil || got != "12345678" {
				t.Fatal("expected exactly eight bytes")
			}
			checkRest(t, r, "!")
		})
	}
}

// quietly is expect without the reply in its message.
func (s *statusServer) quietly(t *testing.T, want string) {
	t.Helper()
	if got, err := exchange(s.host, s.request()); err != nil || got != want {
		t.Fatal("unexpected reply to a pair request", len(got), err == nil)
	}
}

func holdPairPort(t *testing.T, port int) net.Listener {
	t.Helper()
	held, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal("cannot hold a saved port")
	}
	return held
}

func pairSavedFiles(t *testing.T, pair [2]*idleTrial) map[string]string {
	t.Helper()
	files := savedFiles(t, pair[0].base)
	maps.Copy(files, savedFiles(t, pair[1].base))
	return files
}

// removePairFiles removes only the exact files of a trial that has ended, one by
// one. The receipt has another name in the idle trial and no name after a failure.
// The errors never include a path.
func removePairFiles(p preparedPair, receipt string) error {
	journal := p.path(0, pairState)
	names := []string{pairClaimFile, "volume-00000001", "volume-00000002", "volume.img"}
	if receipt != "" {
		names = slices.Insert(names, 1, receipt)
	}
	if !p.holds(pairState) || !holdsOnly(journal, names...) {
		return errors.New("kept a used pair with unexpected files")
	}
	var remove []string
	for _, name := range names {
		remove = append(remove, filepath.Join(journal, name))
	}
	for _, path := range append(remove, journal, p.path(1, pairState)) {
		if os.Remove(path) != nil {
			return errors.New("kept the rest of a used pair after a failed removal")
		}
	}
	return nil
}
