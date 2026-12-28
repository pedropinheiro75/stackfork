//go:build enginevm

package apple

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

var allPairBoots = []string{"pair-create", "pair-resume", "pair-http"}

// pairRun is one trial with the real ports and the fake guest.
type pairRun struct {
	pairTrial
	inputs         [2]PairInput
	prepared       preparedPair
	bundle, kernel string
	journal        string
	sink           demandSink
	cancel         context.CancelFunc
	done           chan struct{}
	err            error
}

func newPairRun(t *testing.T, bundle, kernel string) *pairRun {
	t.Helper()
	r := &pairRun{
		pairTrial: newPairTrial(), inputs: newPairInputs(t), bundle: bundle, kernel: kernel,
		sink: make(demandSink, 4), done: make(chan struct{}),
	}
	r.power = steadyPower
	var err error
	if r.prepared, err = readPair(r.inputs); err != nil {
		t.Fatal(err)
	}
	r.journal = r.prepared.path(0, pairState)
	return r
}

// start runs the trial in the background. The test must call wait.
func (r *pairRun) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	r.cancel = cancel
	go func() {
		defer close(r.done)
		r.err = r.run(ctx, r.inputs, r.bundle, r.kernel, r.sink)
	}()
	// Join the owner before the test's files and boot pins go away.
	t.Cleanup(func() {
		cancel()
		<-r.done
	})
}

// published waits for both URLs of the last boot.
func (r *pairRun) published(t *testing.T) [2]*statusServer {
	t.Helper()
	select {
	case <-r.done:
		t.Fatal("no publication", r.err, r.fault())
	case lines := <-r.sink:
		var hosts [2]string
		for i := range hosts {
			hosts[i] = pairHost(r.prepared.port(i))
		}
		return splitPairURLs(t, lines, hosts)
	}
	return [2]*statusServer{}
}

func pairHost(port int) string {
	return (&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}).String()
}

func (r *pairRun) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(time.Minute):
		t.Fatal("the pair trial did not return")
	}
	if len(r.sink) != 0 {
		t.Fatal("unexpected publication", len(r.sink))
	}
	return r.err
}

func (r *pairRun) fault() string {
	data, _ := os.ReadFile(filepath.Join(r.journal, fakeFault))
	return string(data)
}

// checkFree requires that nobody listens on either port. After a visit an old
// connection can still block an exclusive bind.
func (r *pairRun) checkFree(t *testing.T) {
	t.Helper()
	for i := range r.inputs {
		if ports.Listening(r.prepared.port(i)) {
			t.Fatal("pair port still open", i)
		}
	}
}

// checkUnconfirmed requires a used pair with both claims, a stopped journal at
// this generation, no boot files and no receipt. A new trial must refuse it.
func (r *pairRun) checkUnconfirmed(t *testing.T, generation uint64) {
	t.Helper()
	r.checkUnconfirmedAt(t, generation, generation)
}

// checkUnconfirmedAt is checkUnconfirmed for two different generations.
func (r *pairRun) checkUnconfirmedAt(t *testing.T, first, second uint64) {
	t.Helper()
	r.checkFree(t)
	checkPairRecords(t, r.prepared, first, second)
	checkPairClaims(t, r.prepared)
	for _, name := range []string{"boot", pairReceiptFile, pairIdleReceiptFile} {
		if _, err := os.Lstat(filepath.Join(r.journal, name)); !os.IsNotExist(err) {
			t.Fatal("unexpected file after a failure", name, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(r.journal, "volume.img")); err != nil {
		t.Fatal("the failed trial lost its disk", err)
	}
	r.refuseAgain(t)
}

// refuseAgain runs the same pair once more in every trial. It must change
// nothing.
func (r *pairRun) refuseAgain(t *testing.T) {
	t.Helper()
	before := pairFiles(t, r.inputs)
	next := newPairTrial()
	next.reserve = func(forward.Service, int) (pairPort, error) {
		t.Error("a used pair reached the ports")
		return nil, net.ErrClosed
	}
	silent := writerFunc(func(p []byte) (int, error) {
		t.Error("a used pair published URLs")
		return len(p), nil
	})
	for _, form := range []string{"plain", "idle", "save"} {
		next.idle, next.save = form == "idle", form == "save"
		for _, inputs := range [][2]PairInput{r.inputs, {r.inputs[1], r.inputs[0]}} {
			if err := next.run(t.Context(), inputs, r.bundle, r.kernel, silent); err == nil || errors.Is(err, ErrPairAttempt) {
				t.Fatal("accepted a used pair", form, err)
			}
		}
	}
	if pairFiles(t, r.inputs) != before {
		t.Fatal("a refused trial changed the used pair")
	}
}

func TestPairTrial(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	r := newPairRun(t, bundle, kernel)
	checkouts := [2]string{treeOf(t, r.inputs[0].Root), treeOf(t, r.inputs[1].Root)}
	r.start(t)
	urls := r.published(t)
	if got := pairBoots(t, r.journal); !slices.Equal(got, allPairBoots) {
		t.Fatal("published before the cold restart", got)
	}
	// Another trial cannot use either preparation in the meantime.
	for _, inputs := range [][2]PairInput{r.inputs, {r.inputs[1], r.inputs[0]}} {
		if err := ServePair(t.Context(), inputs, bundle, kernel, io.Discard); err == nil || errors.Is(err, ErrPairAttempt) {
			t.Fatal("a second trial took part of the pair", err)
		}
	}
	refuseCrossed(t, urls)
	urls[1].expect(t, urls[1].request(), demandBusy)
	urls[0].expect(t, urls[0].request(), pairVerifiedReply)
	urls[0].expect(t, urls[0].request(), demandBusy)
	urls[1].expect(t, urls[1].request(), pairVerifiedReply)
	if err := r.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	r.checkFree(t)
	checkPairJournal(t, r.prepared, 4)
	for i, in := range r.inputs {
		if treeOf(t, in.Root) != checkouts[i] {
			t.Fatal("the trial changed a checkout", i)
		}
	}
	if r.prepared.current() != nil || !r.prepared.holds(pairState) {
		t.Fatal("the trial changed a preparation")
	}

	// The two digests differ, so this also refuses them in the other order.
	if checkPairReceipt(t, r.prepared) != fakePairDigests(t, r.prepared) {
		t.Fatal("the receipt does not match the saved value of each project")
	}
	r.refuseAgain(t)
}

// treeOf describes one checkout.
func treeOf(t *testing.T, root string) string {
	t.Helper()
	return pairFiles(t, [2]PairInput{{root, root}, {root, root}})
}

// checkPairReceipt compares the receipt with both preparations, both claims
// and the detached disk. It returns the two different value digests in the
// order of the receipt. Only a caller that knows the disk layout can tell
// whether each one belongs to its project.
func checkPairReceipt(t *testing.T, p preparedPair) [2]string {
	t.Helper()
	journal := p.path(0, pairState)
	data, err := trialFile(filepath.Join(journal, pairReceiptFile), true)
	if err != nil {
		t.Fatal("missing pair receipt")
	}
	var got pairReceipt
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal("invalid pair receipt")
	}
	return comparePairReceipt(t, p, got)
}

// comparePairReceipt checks the part that both trials save.
func comparePairReceipt(t *testing.T, p preparedPair, got pairReceipt) [2]string {
	t.Helper()
	path := filepath.Join(p.path(0, pairState), "volume.img")
	disk, err := recovery.InspectDisk(t.Context(), path)
	if err != nil {
		t.Fatal("cannot verify the detached pair disk")
	}
	want := pairReceipt{
		Version: 1, Manifests: [2]string{p.apps[0].manifestHash, p.apps[1].manifestHash}, Values: got.Values,
		DiskSize: 32 << 20, DiskSHA256: hex.EncodeToString(disk.SHA256[:]),
	}
	if got != want {
		t.Fatal("the pair receipt does not match the saved files")
	}
	for _, value := range got.Values {
		if raw, err := hex.DecodeString(value); err != nil || len(raw) != 32 {
			t.Fatal("invalid value digest")
		}
	}
	if got.Values[0] == got.Values[1] {
		t.Fatal("both projects have the same saved value")
	}
	checkPairClaims(t, p)
	return got.Values
}

// checkPairClaims requires the same claim on both preparations.
func checkPairClaims(t *testing.T, p preparedPair) {
	t.Helper()
	first, err := trialFile(filepath.Join(p.path(0, pairState), pairClaimFile), true)
	if err != nil {
		t.Fatal("missing pair claim")
	}
	second, err := trialFile(p.path(1, pairState), true)
	if err != nil || string(first) != string(second) ||
		!strings.HasPrefix(string(first), "stackfork/pair-claim/v1\n"+p.apps[0].manifestHash+"\n"+p.apps[1].manifestHash+"\n") {
		t.Fatal("the two preparations have different claims")
	}
}

// sharePairDir gives the group access to a private directory. The returned
// function takes it back.
func sharePairDir(t *testing.T, path string) (undo func()) {
	t.Helper()
	set := func(mode os.FileMode) {
		t.Helper()
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	set(0750)
	return func() { set(0700) }
}

// No refusal may start a launcher, publish a URL or leave a file.
func TestPairTrialRefusals(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	hold := func(t *testing.T, port int) {
		t.Helper()
		held, err := net.Listen("tcp4", pairHost(port))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { held.Close() })
	}
	errPort := errors.New("port")
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r *pairRun)
		want  error // any refusal if nil
	}{
		{"same_project", func(_ *testing.T, r *pairRun) { r.inputs[1] = r.inputs[0] }, composeplan.ErrIdentity},
		{"crossed_states", func(_ *testing.T, r *pairRun) {
			r.inputs[0].State, r.inputs[1].State = r.inputs[1].State, r.inputs[0].State
		}, composeplan.ErrIdentity},
		{"same_port", func(t *testing.T, r *pairRun) {
			r.inputs[1].State = pairStateOn(t, r.inputs[1].Root, r.prepared.port(0))
		}, composeplan.ErrIdentity},
		{"earlier_trial", func(t *testing.T, r *pairRun) {
			if err := os.Mkdir(r.prepared.path(1, "guest-cycle"), 0700); err != nil {
				t.Fatal(err)
			}
		}, errPairState},
		{"shared_state", func(t *testing.T, r *pairRun) {
			if err := os.Chmod(r.inputs[1].State, 0750); err != nil {
				t.Fatal(err)
			}
		}, composeplan.ErrIdentity},
		{"no_kernel", func(_ *testing.T, r *pairRun) { r.kernel = "" }, errBootFile},
		{"wrong_kernel", func(t *testing.T, r *pairRun) { r.kernel = physicalTemp(t) }, errBootFile},
		{"wrong_bundle", func(t *testing.T, r *pairRun) { r.bundle = physicalTemp(t) }, errBootFile},
		{"bundle_in_state", func(_ *testing.T, r *pairRun) { r.bundle = r.inputs[1].State }, composeplan.ErrIdentity},
		{"busy_first_port", func(t *testing.T, r *pairRun) { hold(t, r.prepared.port(0)) }, nil},
		{"busy_second_port", func(t *testing.T, r *pairRun) { hold(t, r.prepared.port(1)) }, nil},
		{"failed_second_port", func(t *testing.T, r *pairRun) {
			r.reserve = func(service forward.Service, port int) (pairPort, error) {
				if service == r.prepared.service(1) {
					return nil, errPort
				}
				return reservePairPort(service, port)
			}
		}, errPort},
		// The checks after the reservations see a change made during them.
		{"changed_while_binding", func(t *testing.T, r *pairRun) {
			r.reserve = func(service forward.Service, port int) (pairPort, error) {
				if service == r.prepared.service(1) {
					writePairFile(t, filepath.Join(r.inputs[0].Root, "compose.yaml"), "services: {}\n")
				}
				return reservePairPort(service, port)
			}
		}, errPairState},
		{"shared_while_binding", func(t *testing.T, r *pairRun) {
			r.reserve = func(service forward.Service, port int) (pairPort, error) {
				if service == r.prepared.service(1) {
					sharePairDir(t, r.inputs[1].State)
				}
				return reservePairPort(service, port)
			}
		}, composeplan.ErrIdentity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPairRun(t, bundle, kernel)
			r.power = func() (powerState, error) {
				t.Error("a refused trial reached the launcher")
				return steadyPower()
			}
			tc.setup(t, r)
			silent := writerFunc(func(p []byte) (int, error) {
				t.Error("a refused trial published URLs")
				return len(p), nil
			})
			err := r.run(t.Context(), r.inputs, r.bundle, r.kernel, silent)
			if err == nil || errors.Is(err, ErrPairAttempt) || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a refusal before the claims", err)
			}
			for i := range r.inputs {
				if _, err := os.Lstat(r.prepared.path(i, pairState)); !os.IsNotExist(err) {
					t.Fatal("a refused trial claimed a preparation", i, err)
				}
			}
			// A failure on one port must release the other one at once. No
			// connection was accepted, so an exclusive bind works too.
			for i := range r.inputs {
				if tc.name == "busy_first_port" && i == 0 || tc.name == "busy_second_port" && i == 1 {
					continue
				}
				port, err := reservePairPort(r.prepared.service(i), r.prepared.port(i))
				if err != nil {
					t.Fatal("a refused trial kept a port", i, err)
				}
				if err := port.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
		})
	}

	t.Run("canceled", func(t *testing.T) {
		r := newPairRun(t, bundle, kernel)
		before := pairFiles(t, r.inputs)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := r.run(ctx, r.inputs, bundle, kernel, io.Discard); !errors.Is(err, context.Canceled) || errors.Is(err, ErrPairAttempt) {
			t.Fatal("expected a cancellation before the claims", err)
		}
		if pairFiles(t, r.inputs) != before {
			t.Fatal("a canceled trial changed the preparations")
		}
	})
}

// A guest that fails at any point ends the trial. Its state stays, and nothing
// confirms it.
func TestPairTrialGuestFailures(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	for _, tc := range []struct {
		name, fault string
		generation  uint64
		want        error // any failure if nil
	}{
		{"one_job", fakePairOneJob + "@pair-create", 2, errPairJobs},
		{"unclean_create", fakePairUnclean + "@pair-create", 2, nil},
		{"replaced_disk", fakePairReplaced + "@pair-create", 2, recovery.ErrInvalid},
		{"unwritten_disk", fakePairUnwritten + "@pair-resume", 3, recovery.ErrInvalid},
		{"unclean_resume", fakePairUnclean + "@pair-resume", 3, nil},
		{"one_job_after_restart", fakePairOneJob + "@pair-http", 4, errPairJobs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPairFault(t, kernel, tc.fault)
			r := newPairRun(t, bundle, kernel)
			r.start(t)
			if err := r.wait(t); !errors.Is(err, ErrPairAttempt) || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a failed attempt", err, r.fault())
			}
			r.checkUnconfirmed(t, tc.generation)
			if got := pairBoots(t, r.journal); len(got) != int(tc.generation)-1 {
				t.Fatal("wrong number of boots after a failure", got)
			}
		})
	}
	// These faults show up only on a visit. The caller gets no confirmation,
	// and the other project gets no visit.
	for name, tc := range map[string]struct {
		fault string
		want  error
	}{
		"crossed_value":   {fakePairCrossed, errPairReply},
		"stale_challenge": {fakePairStale, errPairReply},
		"lost_job":        {fakePairLostJob, errPairJobs},
		"lost_reply":      {fakePairLostReply, nil},
	} {
		t.Run(name, func(t *testing.T) {
			setPairFault(t, kernel, tc.fault+"@pair-http")
			r := newPairRun(t, bundle, kernel)
			r.start(t)
			urls := r.published(t)
			// A lost guest can end the owner before it replies.
			if got, err := exchange(urls[0].host, urls[0].request()); got != demandFailed && (tc.want != nil || got != "") {
				t.Fatal("unexpected reply to a failed visit", len(got), err)
			}
			if err := r.wait(t); !errors.Is(err, ErrPairAttempt) || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a failed attempt", err, r.fault())
			}
			r.checkUnconfirmed(t, 4)
		})
	}
	t.Run("unclean_end", func(t *testing.T) {
		setPairFault(t, kernel, fakePairUnclean+"@pair-http")
		r := newPairRun(t, bundle, kernel)
		r.start(t)
		// Two verified replies do not confirm the trial.
		for _, url := range r.published(t) {
			url.expect(t, url.request(), pairVerifiedReply)
		}
		if err := r.wait(t); !errors.Is(err, ErrPairAttempt) {
			t.Fatal("expected a failed attempt", err)
		}
		r.checkUnconfirmed(t, 4)
	})
}

// awaitPairBoot returns once the fake guest of this phase has started.
func (r *pairRun) awaitPairBoot(t *testing.T, phase string) {
	t.Helper()
	limit := time.After(30 * time.Second)
	for !slices.Contains(pairBoots(t, r.journal), phase) {
		select {
		case <-r.done:
			t.Fatal("the trial ended before the boot", r.err, r.fault())
		case <-limit:
			t.Fatal("the guest did not start")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// pairLostPort is a reservation whose listener fails when the test says so.
type pairLostPort struct {
	pairPort
	lost chan struct{}
}

func (p pairLostPort) Wait() error {
	<-p.lost
	return net.ErrClosed
}

// Everything on the host can also end the trial, during a boot or between the
// two visits.
func TestPairTrialInterrupted(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	t.Run("canceled_boot", func(t *testing.T) {
		setPairFault(t, kernel, fakePairHang+"@pair-resume")
		r := newPairRun(t, bundle, kernel)
		r.start(t)
		r.awaitPairBoot(t, "pair-resume")
		began := time.Now()
		r.cancel()
		if err := r.wait(t); !errors.Is(err, ErrPairAttempt) {
			t.Fatal("expected a canceled attempt", err)
		}
		if elapsed := time.Since(began); elapsed > 5*time.Second {
			t.Fatal("the launcher outlived the cancellation", elapsed)
		}
		r.checkUnconfirmed(t, 3)
	})
	t.Run("suspended_boot", func(t *testing.T) {
		setPairFault(t, kernel, "")
		r := newPairRun(t, bundle, kernel)
		// Each boot starts with its own sample. A later one that differs means
		// that the host slept.
		samples := 0
		r.power = func() (powerState, error) {
			if samples++; samples > 3 {
				return powerState{"later sleep", "later wake"}, nil
			}
			return steadyPower()
		}
		r.start(t)
		if err := r.wait(t); !errors.Is(err, ErrPairAttempt) {
			t.Fatal("expected an interrupted attempt", err)
		}
		r.checkUnconfirmed(t, 2)
	})
	t.Run("lost_port", func(t *testing.T) {
		setPairFault(t, kernel, fakePairHang+"@pair-create")
		r := newPairRun(t, bundle, kernel)
		lost := make(chan struct{})
		r.reserve = func(service forward.Service, port int) (pairPort, error) {
			p, err := reservePairPort(service, port)
			if err != nil || service != r.prepared.service(1) {
				return p, err
			}
			return pairLostPort{p, lost}, nil
		}
		r.start(t)
		lose := sync.OnceFunc(func() { close(lost) })
		t.Cleanup(lose) // the trial waits for this listener
		r.awaitPairBoot(t, "pair-create")
		lose()
		if err := r.wait(t); !errors.Is(err, ErrPairAttempt) || !errors.Is(err, net.ErrClosed) {
			t.Fatal("expected a lost port", err)
		}
		r.checkUnconfirmed(t, 2)
	})
	t.Run("expired_visits", func(t *testing.T) {
		setPairFault(t, kernel, "")
		r := newPairRun(t, bundle, kernel)
		r.visits = 6 * time.Second
		r.start(t)
		urls := r.published(t)
		urls[0].expect(t, urls[0].request(), pairVerifiedReply)
		if err := r.wait(t); !errors.Is(err, ErrPairAttempt) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("expected the end of the visits", err)
		}
		r.checkUnconfirmed(t, 4)
	})

	// Each change comes after the first verified reply. The second visit must
	// fail, although the guest still has the right value.
	for name, change := range map[string]func(t *testing.T, r *pairRun) (undo func()){
		"changed_checkout": func(t *testing.T, r *pairRun) func() {
			path := filepath.Join(r.inputs[0].Root, "compose.yaml")
			_, undo := keepFile(t, path)
			writePairFile(t, path, "services: {}\n")
			return undo
		},
		"replaced_claim": func(t *testing.T, r *pairRun) func() {
			path := r.prepared.path(1, pairState)
			aside := filepath.Join(physicalTemp(t), "claim")
			if err := swapFile(path, aside); err != nil {
				t.Fatal(err)
			}
			return func() {}
		},
		"other_trial": func(t *testing.T, r *pairRun) func() {
			path := r.prepared.path(1, "guest-probe")
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			return func() { os.Remove(path) }
		},
		"shared_state":   func(t *testing.T, r *pairRun) func() { return sharePairDir(t, r.inputs[1].State) },
		"shared_journal": func(t *testing.T, r *pairRun) func() { return sharePairDir(t, r.journal) },
	} {
		t.Run(name, func(t *testing.T) {
			setPairFault(t, kernel, "")
			r := newPairRun(t, bundle, kernel)
			r.start(t)
			urls := r.published(t)
			urls[0].expect(t, urls[0].request(), pairVerifiedReply)
			undo := change(t, r)
			urls[1].expect(t, urls[1].request(), demandFailed)
			if err := r.wait(t); !errors.Is(err, ErrPairAttempt) {
				t.Fatal("expected a failed attempt", err)
			}
			undo()
			r.checkUnconfirmed(t, 4)
		})
	}
}

// Two preparations claimed by different pairs must both stay as they are.
func TestPairClaim(t *testing.T) {
	inputs := newPairInputs(t)
	p, err := readPair(inputs)
	if err != nil {
		t.Fatal(err)
	}
	journal := p.path(0, pairState)
	if err := os.Mkdir(journal, 0700); err != nil {
		t.Fatal(err)
	}
	claim, err := p.claim(journal)
	if err != nil || claim.current() != nil {
		t.Fatal("refused a new claim", err)
	}
	before := pairFiles(t, inputs)
	if _, err := p.claim(journal); !errors.Is(err, os.ErrExist) {
		t.Fatal("claimed the first preparation twice", err)
	}
	if _, err := p.claim(physicalTemp(t)); !errors.Is(err, os.ErrExist) {
		t.Fatal("claimed the second preparation twice", err)
	}
	if pairFiles(t, inputs) != before {
		t.Fatal("a refused claim changed the files")
	}
	for i, path := range claim.paths {
		data, undo := keepFile(t, path)
		data[len(data)-2] ^= 1
		writeTrialFile(t, path, data)
		if claim.current() == nil {
			t.Error("accepted a changed claim", i)
		}
		undo()
		if claim.current() != nil {
			t.Fatal("refused the restored claim", i)
		}
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if claim.current() == nil {
			t.Error("accepted a public claim", i)
		}
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := swapFile(claim.paths[1], filepath.Join(physicalTemp(t), "claim")); err != nil {
		t.Fatal(err)
	}
	if claim.current() == nil {
		t.Error("accepted a replaced claim")
	}
}
