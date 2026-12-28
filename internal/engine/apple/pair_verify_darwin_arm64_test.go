//go:build enginevm

package apple

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

// The real helper accepts one form of the command. The pair is finished, but this
// build has no pins for the boot files, so no call reaches a boot.
func TestPairVerifyHelper(t *testing.T) {
	inputs, work := newPairInputs(t), physicalTemp(t)
	prepared, err := readPair(inputs)
	if err != nil {
		t.Fatal(err)
	}
	savePair(t, prepared, false)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	bin := filepath.Join(work, "stackfork-guest")
	build := exec.CommandContext(ctx, "go", "build", "-tags", "enginevm", "-buildvcs=false", "-o", bin, "../../../cmd/stackfork-guest")
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOENV=off", "GOWORK=off", "GOFLAGS=", "GOPROXY=off", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build helper: %v %s", err, out)
	}
	owner, held := servePipe(t)
	defer held.Close()
	before := pairFiles(t, inputs)
	run := func(name string, owned bool, code int, want string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Dir, cmd.Env = work, []string{}
		if owned {
			cmd.ExtraFiles = []*os.File{owner}
		}
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || string(out) != want {
			t.Errorf("%s: %v, %d bytes of output", name, cmd.ProcessState, len(out))
		}
	}
	const (
		usage = "usage: stackfork-guest pair-verify-owned -boot-inputs DIR ROOT_A STATE_A ROOT_B STATE_B\n"
		other = "usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR\n"
	)
	kernel := physicalTemp(t)
	valid := []string{"pair-verify-owned", "-boot-inputs", kernel, inputs[0].Root, inputs[0].State, inputs[1].Root, inputs[1].State}
	for name, args := range map[string][]string{
		"no arguments":   valid[:1],
		"no boot inputs": slices.Delete(slices.Clone(valid), 1, 3),
		"two inputs":     slices.Insert(slices.Clone(valid), 1, "-boot-inputs", kernel),
		"three paths":    valid[:6],
		"five paths":     append(slices.Clone(valid), kernel),
		"visits":         slices.Insert(slices.Clone(valid), 1, "-visits", "1"),
	} {
		run(name, true, 2, usage, args...)
	}
	for _, verb := range []string{"pair-verify", "pair-verified-owned", "verify"} {
		run(verb, true, 2, other, slices.Replace(slices.Clone(valid), 0, 1, verb)...)
	}
	run("no pins", true, 1, "guest pair not verified\n", valid...)
	run("no owner", false, 1, "guest pair not verified\n", valid...)
	if pairFiles(t, inputs) != before {
		t.Fatal("a refused verification changed the pair")
	}
}

// newPairVerifying is a verification of a finished pair. Its output must stay
// empty, which wait checks.
func newPairVerifying(t *testing.T, bundle, kernel string, idle bool) *pairReopening {
	t.Helper()
	r := newPairReopening(t, bundle, kernel, idle)
	r.alone = true
	return r
}

// confirmed makes one whole successful verification.
func (r *pairReopening) confirmed(t *testing.T) {
	t.Helper()
	r.start(t)
	if err := r.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
}

// Both pairs come from a real trial. Nobody visits a verification, and a reopen
// still accepts the same files after two of them.
func TestPairVerify(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	for _, name := range []string{"saved", "idle"} {
		t.Run(name, func(t *testing.T) {
			idle := name == "idle"
			var trial *pairRun
			if idle {
				trial = newPairIdleRun(t, bundle, kernel)
				trial.start(t)
				for _, url := range trial.publishedIdle(t) {
					url.expect(t, url.request(), pairVerifiedReply)
				}
			} else {
				trial = newPairSaving(t, bundle, kernel)
				trial.start(t)
			}
			if err := trial.wait(t); err != nil {
				t.Fatal(err, trial.fault())
			}
			// Only the fake guest writes this file to the journal.
			if err := os.Remove(filepath.Join(trial.journal, fakePairBoots)); err != nil {
				t.Fatal(err)
			}

			r := openPairReopening(t, trial.prepared, bundle, kernel, idle)
			r.alone = true
			before := r.evidence(t)
			for boots := range 2 {
				r.confirmed(t)
				if got := pairBoots(t, r.temp); len(got) != boots+1 || got[boots] != r.phase {
					t.Fatal("expected one new guest for each call", got)
				}
				r.unchanged(t, before)
			}
			r.alone = false
			r.verified(t)
			r.unchanged(t, before)
			// A verification never makes the preparations usable for a trial.
			trial.refuseAgain(t)
			r.unchanged(t, before)
		})
	}
}

// Every refusal comes before a copy or a boot and changes nothing.
func TestPairVerifyRefusals(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, r *pairReopening)
		want  error // any refusal if nil
	}{
		{"unused", func(t *testing.T, r *pairReopening) { r.inputs = newPairInputs(t) }, nil},
		{"swapped", func(_ *testing.T, r *pairReopening) { r.inputs[0], r.inputs[1] = r.inputs[1], r.inputs[0] }, nil},
		{"wrong_bundle", func(t *testing.T, r *pairReopening) { r.bundle = physicalTemp(t) }, errBootFile},
		{"unfinished", func(t *testing.T, r *pairReopening) {
			if err := os.Remove(filepath.Join(r.journal, pairReceiptFile)); err != nil {
				t.Fatal(err)
			}
		}, errPairEvidence},
		{"changed_disk", func(t *testing.T, r *pairReopening) {
			path := filepath.Join(r.journal, pairDiskFile)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			writeTrialFile(t, path, damagePairFile(t, pairDiskFile, data))
		}, errPairEvidence},
		{"locked", func(t *testing.T, r *pairReopening) {
			store, err := recovery.OpenCommitted(r.journal)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { store.Close() })
		}, syscall.EWOULDBLOCK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPairVerifying(t, bundle, kernel, false)
			tc.setup(t, r)
			if err := r.refuse(t, tc.name); tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected another refusal", err)
			}
		})
	}
	for i, name := range []string{"busy_first_port", "busy_second_port"} {
		t.Run(name, func(t *testing.T) {
			r := newPairVerifying(t, bundle, kernel, true)
			held, err := net.Listen("tcp4", pairHost(r.prepared.port(i)))
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			busy := *r
			busy.reserve = reservePairPort
			busy.refuse(t, name)
			if ports.Listening(r.prepared.port(1 - i)) {
				t.Fatal("a refusal kept the other port")
			}
		})
	}
}

// Both reads and a clean end of the guest are needed. A failure confirms nothing
// and leaves the pair as it was, so a later call can still verify it.
func TestPairVerifyGuestFailures(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	r := newPairVerifying(t, bundle, kernel, true)
	before := r.evidence(t)
	boots := 0
	for _, tc := range []struct {
		name, fault string
		want        error // any failure if nil
	}{
		{"one_job", fakePairOneJob + "@pair-reopen-idle", errPairJobs},
		{"first_value", fakePairCrossed + "@pair-reopen-idle", errPairReply},
		{"second_value", fakePairCrossed + "@pair-reopen-idle+1", errPairReply},
		{"second_challenge", fakePairStale + "@pair-reopen-idle+1", errPairReply},
		{"lost_job", fakePairLostJob + "@pair-reopen-idle+1", errPairJobs},
		{"lost_second_reply", fakePairLostReply + "@pair-reopen-idle+1", nil},
		{"unclean_end", fakePairUnclean + "@pair-reopen-idle", nil},
		{"unwritten_copy", fakePairUnwritten + "@pair-reopen-idle", recovery.ErrInvalid},
		{"replaced_copy", fakePairReplaced + "@pair-reopen-idle", recovery.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPairFault(t, kernel, tc.fault)
			r.start(t)
			if err := r.wait(t); err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a failed verification", err, r.fault())
			}
			if boots++; len(pairBoots(t, r.temp)) != boots {
				t.Fatal("a failed verification repeated or skipped its boot")
			}
			r.unchanged(t, before)
		})
	}
	setPairFault(t, kernel, "")
	r.confirmed(t)
	r.unchanged(t, before)

	// No check before the boot can notice another valid digest in the receipt.
	t.Run("other_value", func(t *testing.T) {
		for _, idle := range []bool{false, true} {
			r := newPairVerifying(t, bundle, kernel, idle)
			path := filepath.Join(r.journal, pairJournal(idle)[1])
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			values := receiptValues(t, data)
			swapped := strings.NewReplacer(values[0], values[1], values[1], values[0]).Replace(string(data))
			for i, receipt := range [][]byte{[]byte(swapped), wrongSecondValue(t, data)} {
				writeTrialFile(t, path, receipt)
				before := r.evidence(t)
				r.start(t)
				if err := r.wait(t); err == nil {
					t.Fatal("verified a wrong digest", idle, i)
				}
				if got := pairBoots(t, r.temp); len(got) != i+1 {
					t.Fatal("refused the digest without a guest", idle, len(got))
				}
				r.unchanged(t, before)
			}
			writeTrialFile(t, path, data)
			before := r.evidence(t)
			r.confirmed(t)
			r.unchanged(t, before)
		}
	})
}

// Everything on the host can also end a verification. Only the changes that a case
// makes itself may stay.
func TestPairVerifyInterrupted(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	booted := func(t *testing.T, r *pairReopening) {
		t.Helper()
		limit := time.After(30 * time.Second)
		for len(pairBoots(t, r.temp)) == 0 {
			select {
			case <-r.done:
				t.Fatal("the verification ended before the boot", r.err, r.fault())
			case <-limit:
				t.Fatal("the guest did not start")
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	t.Run("canceled", func(t *testing.T) {
		setPairFault(t, kernel, fakePairHang+"@pair-reopen-plain")
		r := newPairVerifying(t, bundle, kernel, false)
		r.reserve = reservePairPort // the saved ports
		before := r.evidence(t)
		r.start(t)
		booted(t, r)
		// The owner holds the journal and both ports, but no route is open.
		if _, err := openPairSource(t.Context(), r.prepared); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatal("expected a locked source", err)
		}
		for i := range r.inputs {
			conn, err := net.DialTimeout("tcp4", pairHost(r.prepared.port(i)), 2*time.Second)
			if err != nil {
				t.Fatal("the verification does not hold a port", i, err)
			}
			if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if data, err := io.ReadAll(conn); err != nil || len(data) != 0 {
				t.Error("the verification did not close a connection at once", i, len(data), err)
			}
			conn.Close()
		}
		began := time.Now()
		r.cancel()
		if err := r.wait(t); err == nil {
			t.Fatal("expected a canceled verification")
		}
		if elapsed := time.Since(began); elapsed > 5*time.Second {
			t.Fatal("the launcher outlived the cancellation", elapsed)
		}
		for i := range r.inputs {
			if ports.Listening(r.prepared.port(i)) {
				t.Fatal("a canceled verification kept a port", i)
			}
		}
		r.unchanged(t, before)
	})
	t.Run("lost_port", func(t *testing.T) {
		setPairFault(t, kernel, fakePairHang+"@pair-reopen-plain")
		r := newPairVerifying(t, bundle, kernel, false)
		reserve, lost := r.reserve, make(chan struct{})
		r.reserve = func(service forward.Service, port int) (pairPort, error) {
			p, err := reserve(service, port)
			if err != nil || service != r.prepared.service(1) {
				return p, err
			}
			return pairLostPort{p, lost}, nil
		}
		before := r.evidence(t)
		r.start(t)
		lose := sync.OnceFunc(func() { close(lost) })
		t.Cleanup(lose) // the verification waits for this listener
		booted(t, r)
		lose()
		if err := r.wait(t); !errors.Is(err, net.ErrClosed) {
			t.Fatal("expected a lost port", err)
		}
		r.unchanged(t, before)
	})
	t.Run("suspended", func(t *testing.T) {
		setPairFault(t, kernel, "")
		r := newPairVerifying(t, bundle, kernel, false)
		// A sample that differs from the first one means that the host slept.
		samples := 0
		r.power = func() (powerState, error) {
			if samples++; samples > 1 {
				return powerState{"later sleep", "later wake"}, nil
			}
			return steadyPower()
		}
		before := r.evidence(t)
		r.start(t)
		if err := r.wait(t); err == nil {
			t.Fatal("expected an interrupted verification")
		}
		r.unchanged(t, before)
	})

	// The guest still has the right values, but the source is another one.
	for _, tc := range []struct {
		name   string
		change func(r *pairReopening, aside string) error
		want   error
	}{
		{"replaced_disk", func(r *pairReopening, aside string) error {
			return swapFile(filepath.Join(r.journal, pairDiskFile), aside)
		}, errPairEvidence},
		{"replaced_receipt", func(r *pairReopening, aside string) error {
			return swapFile(filepath.Join(r.journal, pairReceiptFile), aside)
		}, errPairEvidence},
		{"changed_checkout", func(r *pairReopening, _ string) error {
			return os.WriteFile(filepath.Join(r.inputs[0].Root, "compose.yaml"), []byte("services: {}\n"), 0600)
		}, composeplan.ErrIdentity},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPairFault(t, kernel, "")
			r := newPairVerifying(t, bundle, kernel, false)
			// The owner samples the power on each message of the guest. Hold it at
			// the first one after the boot, which comes before both reads.
			reached, resume := make(chan struct{}), make(chan struct{})
			hold := sync.OnceFunc(func() {
				close(reached)
				select {
				case <-resume:
				case <-t.Context().Done():
				}
			})
			r.power = func() (powerState, error) {
				if boots, _ := os.ReadFile(filepath.Join(r.temp, fakePairBoots)); len(boots) != 0 {
					hold()
				}
				return steadyPower()
			}
			r.start(t)
			select {
			case <-reached:
			case <-r.done:
				t.Fatal("the verification ended before its reads", r.err, r.fault())
			case <-time.After(30 * time.Second):
				t.Fatal("the guest sent nothing")
			}
			if err := tc.change(r, filepath.Join(physicalTemp(t), "aside")); err != nil {
				t.Fatal(err)
			}
			after := r.evidence(t)
			close(resume)
			if err := r.wait(t); !errors.Is(err, tc.want) {
				t.Fatal("expected a changed pair", err)
			}
			r.unchanged(t, after)
		})
	}
}
