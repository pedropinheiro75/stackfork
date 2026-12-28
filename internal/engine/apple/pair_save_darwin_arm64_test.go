//go:build enginevm

package apple

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

// The real helper accepts one form of the command. It never reaches a boot here,
// because this build has no pins for the boot files.
func TestPairSaveHelper(t *testing.T) {
	inputs, work := newPairInputs(t), physicalTemp(t)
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
		usage = "usage: stackfork-guest pair-save-owned -boot-inputs DIR ROOT_A STATE_A ROOT_B STATE_B\n"
		other = "usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR\n"
	)
	kernel := physicalTemp(t)
	valid := []string{"pair-save-owned", "-boot-inputs", kernel, inputs[0].Root, inputs[0].State, inputs[1].Root, inputs[1].State}
	for name, args := range map[string][]string{
		"no arguments":   valid[:1],
		"no boot inputs": slices.Delete(slices.Clone(valid), 1, 3),
		"empty inputs":   slices.Replace(slices.Clone(valid), 2, 3, ""),
		"two inputs":     slices.Insert(slices.Clone(valid), 1, "-boot-inputs", kernel),
		"three paths":    valid[:6],
		"five paths":     append(slices.Clone(valid), kernel),
		"visits":         slices.Insert(slices.Clone(valid), 1, "-visits", "1"),
		"unknown option": slices.Insert(slices.Clone(valid), 1, "-idle"),
	} {
		run(name, true, 2, usage, args...)
	}
	for _, verb := range []string{"pair-save", "pair-saved-owned", "save", "pair-save-owned=1"} {
		run(verb, true, 2, other, slices.Replace(slices.Clone(valid), 0, 1, verb)...)
	}
	run("no pins", true, 1, "guest pair refused\n", valid...)
	run("no owner", false, 1, "guest pair refused\n", valid...)
	if pairFiles(t, inputs) != before {
		t.Fatal("a refused save changed the preparations")
	}
}

// The two reads need no port, route or output. This server has none, so any use
// of them would panic. Each read has a check of the host files on both sides, and
// the first failure ends the save.
func TestPairSaveReads(t *testing.T) {
	steps := []string{"check", "read 0", "check", "check", "read 1", "check"}
	failure := errors.New("step")
	for _, tc := range []struct {
		name string
		at   int // the step that fails, from one
	}{
		{"verified", 0},
		{"changed_before_the_first", 1},
		{"failed_first", 2},
		{"changed_after_the_first", 3},
		{"changed_before_the_second", 4},
		{"failed_second", 5},
		{"changed_after_the_second", 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var seen []string
			step := func(name string) error {
				if seen = append(seen, name); len(seen) == tc.at {
					return failure
				}
				return nil
			}
			s := pairServer{current: func() error { return step("check") }}
			err := s.readBoth(t.Context(), func(_ context.Context, i int) error { return step(fmt.Sprint("read ", i)) })
			want := steps
			if tc.at != 0 {
				want = steps[:tc.at]
			}
			if errors.Is(err, failure) != (tc.at != 0) || !slices.Equal(seen, want) {
				t.Fatal("unexpected steps of a save", seen, err)
			}
		})
	}
	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := pairServer{current: func() error { return nil }}
		reads := 0
		err := s.readBoth(ctx, func(_ context.Context, i int) error {
			// The guest has already answered when the call ends.
			if reads++; i == 1 {
				cancel()
			}
			return nil
		})
		if !errors.Is(err, context.Canceled) || reads != 2 {
			t.Fatal("confirmed a canceled save", reads, err)
		}
	})
}

// newPairSaving is a save of two new preparations. Its output must stay empty,
// which wait checks.
func newPairSaving(t *testing.T, bundle, kernel string) *pairRun {
	t.Helper()
	r := newPairRun(t, bundle, kernel)
	r.save = true
	return r
}

// Nobody visits the save. The first two readers are interrupted, and later ones
// still get both values from the same files.
func TestPairSave(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	trial := newPairSaving(t, bundle, kernel)
	checkouts := [2]string{treeOf(t, trial.inputs[0].Root), treeOf(t, trial.inputs[1].Root)}
	trial.start(t)
	if err := trial.wait(t); err != nil {
		t.Fatal(err, trial.fault())
	}
	if got := pairBoots(t, trial.journal); !slices.Equal(got, allPairBoots) {
		t.Fatal("expected the three boots of a plain pair", got)
	}
	trial.checkFree(t)
	checkPairJournal(t, trial.prepared, 4)
	if checkPairReceipt(t, trial.prepared) != fakePairDigests(t, trial.prepared) {
		t.Fatal("the receipt does not match the saved value of each project")
	}
	for i, in := range trial.inputs {
		if treeOf(t, in.Root) != checkouts[i] {
			t.Fatal("the save changed a checkout", i)
		}
	}
	// Only the fake guest writes this file to the journal.
	if err := os.Remove(filepath.Join(trial.journal, fakePairBoots)); err != nil {
		t.Fatal(err)
	}
	if !holdsNames(trial.journal, "claim", "verified.json", "volume-00000001", "volume-00000002", "volume.img") {
		t.Fatal("a save left other files than a plain pair")
	}

	r := openPairReopening(t, trial.prepared, bundle, kernel, false)
	before := r.evidence(t)
	for visits := range 2 {
		r.start(t)
		urls := r.published(t)
		for _, url := range urls[:visits] {
			url.expect(t, url.request(), pairVerifiedReply)
		}
		r.cancel()
		if err := r.wait(t); !errors.Is(err, context.Canceled) {
			t.Fatal("expected an interrupted reader", visits, err)
		}
		r.unchanged(t, before)
	}
	r.verified(t)
	r.unchanged(t, before)
	r.turns, r.stay = 2, true
	r.verified(t)
	r.unchanged(t, before)
	trial.refuseAgain(t)
	r.unchanged(t, before)
}

// No refusal may start a launcher or claim a preparation. The ports come before
// the claims.
func TestPairSaveRefusals(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	hold := func(i int) func(*testing.T, *pairRun) {
		return func(t *testing.T, r *pairRun) {
			held, err := net.Listen("tcp4", pairHost(r.prepared.port(i)))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { held.Close() })
		}
	}
	for _, tc := range []struct {
		name  string
		busy  int // the port that the case holds, or -1
		setup func(t *testing.T, r *pairRun)
		want  error // any refusal if nil
	}{
		{"earlier_trial", -1, func(t *testing.T, r *pairRun) {
			if err := os.Mkdir(r.prepared.path(1, "guest-cycle"), 0700); err != nil {
				t.Fatal(err)
			}
		}, errPairState},
		{"wrong_bundle", -1, func(t *testing.T, r *pairRun) { r.bundle = physicalTemp(t) }, errBootFile},
		{"busy_first_port", 0, hold(0), nil},
		{"busy_second_port", 1, hold(1), nil},
		{"changed_while_binding", -1, func(t *testing.T, r *pairRun) {
			r.reserve = func(service forward.Service, port int) (pairPort, error) {
				if service == r.prepared.service(1) {
					writePairFile(t, filepath.Join(r.inputs[0].Root, "compose.yaml"), "services: {}\n")
				}
				return reservePairPort(service, port)
			}
		}, errPairState},
		{"canceled", -1, nil, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPairSaving(t, bundle, kernel)
			r.power = func() (powerState, error) {
				t.Error("a refused save reached the launcher")
				return steadyPower()
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.setup != nil {
				tc.setup(t, r)
			} else {
				cancel()
			}
			err := r.run(ctx, r.inputs, r.bundle, r.kernel, r.sink)
			if err == nil || errors.Is(err, ErrPairAttempt) || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a refusal before the claims", err)
			}
			if len(r.sink) != 0 {
				t.Fatal("a refused save published output")
			}
			for i := range r.inputs {
				if _, err := os.Lstat(r.prepared.path(i, pairState)); !os.IsNotExist(err) {
					t.Fatal("a refused save claimed a preparation", i, err)
				}
				if i == tc.busy {
					continue
				}
				port, err := reservePairPort(r.prepared.service(i), r.prepared.port(i))
				if err != nil {
					t.Fatal("a refused save kept a port", i, err)
				}
				if err := port.Close(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

// Both reads and a clean end of the last guest are needed. A failure after two
// good boots leaves stopped records and no receipt, and nobody can use the files.
func TestPairSaveGuestFailures(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	for _, tc := range []struct {
		name, fault string
		want        error // any failure if nil
	}{
		{"first_value", fakePairCrossed + "@pair-http", errPairReply},
		{"second_value", fakePairCrossed + "@pair-http+1", errPairReply},
		{"second_challenge", fakePairStale + "@pair-http+1", errPairReply},
		{"lost_job", fakePairLostJob + "@pair-http+1", errPairJobs},
		{"lost_second_reply", fakePairLostReply + "@pair-http+1", nil},
		{"unclean_end", fakePairUnclean + "@pair-http", nil},
		{"unwritten_disk", fakePairUnwritten + "@pair-http", recovery.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPairFault(t, kernel, tc.fault)
			r := newPairSaving(t, bundle, kernel)
			r.start(t)
			if err := r.wait(t); !errors.Is(err, ErrPairAttempt) || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a failed save", err, r.fault())
			}
			if got := pairBoots(t, r.journal); !slices.Equal(got, allPairBoots) {
				t.Fatal("a failed save repeated or skipped a boot", got)
			}
			r.checkUnsaved(t)
		})
	}
}

// checkUnsaved requires the state of a failed last boot and refuses it to a
// reader too, also without the notes of the fake guest.
func (r *pairRun) checkUnsaved(t *testing.T) {
	t.Helper()
	r.checkUnconfirmed(t, 4)
	for _, name := range []string{fakePairBoots, fakeFault} {
		if err := os.Remove(filepath.Join(r.journal, name)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	if !holdsNames(r.journal, "claim", "volume-00000001", "volume-00000002", "volume.img") {
		t.Fatal("a failed save left unexpected files")
	}
	source, err := openPairSource(t.Context(), r.prepared)
	if err == nil {
		source.close()
	}
	if !errors.Is(err, errPairEvidence) {
		t.Fatal("a reader accepted a failed save", err)
	}
}

// Everything on the host can also end the last boot, although no client waits.
func TestPairSaveInterrupted(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	t.Run("canceled", func(t *testing.T) {
		setPairFault(t, kernel, fakePairHang+"@pair-http")
		r := newPairSaving(t, bundle, kernel)
		r.start(t)
		r.awaitPairBoot(t, "pair-http")
		// Both ports are taken, but no route is open.
		for i := range r.inputs {
			conn, err := net.DialTimeout("tcp4", pairHost(r.prepared.port(i)), 2*time.Second)
			if err != nil {
				t.Fatal("the save does not hold a port", i, err)
			}
			if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if data, err := io.ReadAll(conn); err != nil || len(data) != 0 {
				t.Error("the save did not close a connection at once", i, len(data), err)
			}
			conn.Close()
		}
		began := time.Now()
		r.cancel()
		if err := r.wait(t); !errors.Is(err, ErrPairAttempt) {
			t.Fatal("expected a canceled save", err)
		}
		if elapsed := time.Since(began); elapsed > 5*time.Second {
			t.Fatal("the launcher outlived the cancellation", elapsed)
		}
		r.checkUnsaved(t)
	})
	t.Run("lost_port", func(t *testing.T) {
		setPairFault(t, kernel, fakePairHang+"@pair-http")
		r := newPairSaving(t, bundle, kernel)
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
		t.Cleanup(lose) // the save waits for this listener
		r.awaitPairBoot(t, "pair-http")
		lose()
		if err := r.wait(t); !errors.Is(err, ErrPairAttempt) || !errors.Is(err, net.ErrClosed) {
			t.Fatal("expected a lost port", err)
		}
		r.checkUnsaved(t)
	})
	t.Run("changed_checkout", func(t *testing.T) {
		setPairFault(t, kernel, "")
		r := newPairSaving(t, bundle, kernel)
		path := filepath.Join(r.inputs[0].Root, "compose.yaml")
		_, undo := keepFile(t, path)
		// The owner samples the power on each message of the guest. The first one
		// after the last boot starts comes before both reads.
		change := sync.OnceFunc(func() {
			if err := os.WriteFile(path, []byte("services: {}\n"), 0600); err != nil {
				t.Error(err)
			}
		})
		r.power = func() (powerState, error) {
			if boots, _ := os.ReadFile(filepath.Join(r.journal, fakePairBoots)); strings.Contains(string(boots), "pair-http") {
				change()
			}
			return steadyPower()
		}
		r.start(t)
		if err := r.wait(t); !errors.Is(err, ErrPairAttempt) || !errors.Is(err, composeplan.ErrIdentity) {
			t.Fatal("expected a changed checkout", err)
		}
		undo()
		r.checkUnsaved(t)
	})
}
