//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// pairReopening reads one finished pair through the fake guest. Its private
// copies go to temp, which the test owns.
type pairReopening struct {
	pairTrial
	inputs                  [2]PairInput
	prepared                preparedPair
	bundle, kernel, journal string
	phase                   string
	turns                   int       // visits of a demand session, or zero for a reopen
	stay                    bool      // with turns, a warm session
	alone                   bool      // a verification, which has no visits
	hosts                   [2]string // of the last call
	sink                    demandSink
	cancel                  context.CancelFunc
	done                    chan struct{}
	err                     error
}

// newPairReopening writes a finished pair without a guest.
func newPairReopening(t *testing.T, bundle, kernel string, idle bool) *pairReopening {
	t.Helper()
	inputs := newPairInputs(t)
	p, err := readPair(inputs)
	if err != nil {
		t.Fatal(err)
	}
	savePair(t, p, idle)
	return openPairReopening(t, p, bundle, kernel, idle)
}

func openPairReopening(t *testing.T, p preparedPair, bundle, kernel string, idle bool) *pairReopening {
	t.Helper()
	r := &pairReopening{
		pairTrial: newPairTrial(), inputs: p.inputs, prepared: p, bundle: bundle, kernel: kernel,
		journal: p.path(0, pairState), phase: "pair-reopen-plain",
	}
	if idle {
		r.phase = "pair-reopen-idle"
	}
	r.temp, r.power = physicalTemp(t), steadyPower
	// Old connections can keep a saved port from an exclusive bind for a while.
	// Most tests make several calls, so they use free ports.
	r.reserve = func(service forward.Service, _ int) (pairPort, error) {
		port, err := reservePairPort(service, 0)
		if err == nil {
			for i := range r.hosts {
				if service == p.service(i) {
					r.hosts[i] = port.Address()
				}
			}
		}
		return port, err
	}
	return r
}

// call makes the one call that turns selects, or a verification.
func (r *pairReopening) call(ctx context.Context, out io.Writer) error {
	if r.alone {
		return r.verify(ctx, r.inputs, r.bundle, r.kernel)
	}
	if r.stay {
		return r.warm(ctx, r.inputs, r.bundle, r.kernel, r.turns, out)
	}
	if r.turns != 0 {
		return r.demand(ctx, r.inputs, r.bundle, r.kernel, r.turns, out)
	}
	return r.reopen(ctx, r.inputs, r.bundle, r.kernel, out)
}

// start runs one call in the background. The test must call wait.
func (r *pairReopening) start(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	r.sink, r.cancel, r.done = make(demandSink, 4), cancel, done
	go func() {
		defer close(done)
		r.err = r.call(ctx, r.sink)
	}()
	// Join the owner before the test's files and boot pins go away.
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

func (r *pairReopening) published(t *testing.T) [2]*statusServer {
	t.Helper()
	select {
	case <-r.done:
		t.Fatal("no publication", r.err, r.fault())
	case lines := <-r.sink:
		return splitPairURLs(t, lines, r.hosts)
	}
	return [2]*statusServer{}
}

func (r *pairReopening) wait(t *testing.T) error {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(time.Minute):
		t.Fatal("the reopen did not return")
	}
	if len(r.sink) != 0 {
		t.Fatal("unexpected publication", len(r.sink))
	}
	if errors.Is(r.err, ErrPairAttempt) {
		t.Fatal("a reopen reported a used preparation", r.err)
	}
	r.checkRemoved(t)
	return r.err
}

func (r *pairReopening) fault() string {
	data, _ := os.ReadFile(filepath.Join(r.temp, fakeFault))
	return string(data)
}

func (r *pairReopening) checkRemoved(t *testing.T) {
	t.Helper()
	if left, err := filepath.Glob(filepath.Join(r.temp, "sf-reopen-*")); err != nil || len(left) != 0 {
		t.Fatal("kept a private copy of the disk", len(left), err)
	}
	for _, host := range r.hosts {
		if conn, err := net.DialTimeout("tcp4", host, time.Second); err == nil {
			conn.Close()
			t.Fatal("a port is still open")
		}
	}
}

// evidence identifies every checkout and saved file, with its inode, links and
// change times.
func (r *pairReopening) evidence(t *testing.T) map[string]string {
	t.Helper()
	files := map[string]string{}
	for _, in := range r.prepared.inputs {
		maps.Copy(files, savedFiles(t, in.Root))
		maps.Copy(files, savedFiles(t, in.State))
	}
	return files
}

func (r *pairReopening) unchanged(t *testing.T, before map[string]string) {
	t.Helper()
	if !maps.Equal(r.evidence(t), before) {
		t.Fatal("a reopen changed the saved pair")
	}
}

// verified makes one whole successful reopen.
func (r *pairReopening) verified(t *testing.T) [2]*statusServer {
	t.Helper()
	r.start(t)
	urls := r.published(t)
	for _, url := range urls {
		url.expect(t, url.request(), pairVerifiedReply)
	}
	if err := r.wait(t); err != nil {
		t.Fatal(err, r.fault())
	}
	return urls
}

// Both forms start with a real trial, so this also shows that a reopen accepts
// what the trial writes.
func TestPairReopen(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	for _, name := range []string{"plain", "idle"} {
		t.Run(name, func(t *testing.T) {
			idle := name == "idle"
			trial := newPairRun(t, bundle, kernel)
			if idle {
				trial = newPairIdleRun(t, bundle, kernel)
			}
			trial.start(t)
			var visits []*statusServer
			if idle {
				urls := trial.publishedIdle(t)
				visits = urls[:]
			} else {
				urls := trial.published(t)
				visits = urls[:]
			}
			for _, url := range visits {
				url.expect(t, url.request(), pairVerifiedReply)
			}
			if err := trial.wait(t); err != nil {
				t.Fatal(err, trial.fault())
			}
			// Only the fake guest writes this file to the journal.
			if err := os.Remove(filepath.Join(trial.journal, fakePairBoots)); err != nil {
				t.Fatal(err)
			}

			r := openPairReopening(t, trial.prepared, bundle, kernel, idle)
			before := r.evidence(t)
			var used []string
			for boots := range 2 {
				r.start(t)
				urls := r.published(t)
				if got := pairBoots(t, r.temp); len(got) != boots+1 || got[boots] != r.phase {
					t.Fatal("expected one new guest for each call", got)
				}
				for _, url := range urls {
					if slices.Contains(used, url.target) {
						t.Fatal("published a used path again")
					}
					used = append(used, url.target)
				}
				// The waiting owner excludes every other reader.
				if _, err := openPairSource(t.Context(), r.prepared); !errors.Is(err, syscall.EWOULDBLOCK) {
					t.Fatal("expected a locked source", err)
				}
				refuseCrossed(t, urls)
				urls[1].expect(t, urls[1].request(), demandBusy)
				urls[0].expect(t, urls[0].request(), pairVerifiedReply)
				urls[0].expect(t, urls[0].request(), demandBusy)
				urls[1].expect(t, urls[1].request(), pairVerifiedReply)
				if err := r.wait(t); err != nil {
					t.Fatal(err, r.fault())
				}
				r.unchanged(t, before)
			}
			// A reopen never makes the preparations usable for another trial.
			trial.refuseAgain(t)
			r.unchanged(t, before)
		})
	}
}

// refuse requires a refusal before a boot, a copy or a publication.
func (r *pairReopening) refuse(t *testing.T, name string) error {
	t.Helper()
	before := r.evidence(t)
	quiet := *r
	quiet.power = func() (powerState, error) {
		t.Error("a refused reopen reached the launcher", name)
		return steadyPower()
	}
	err := quiet.call(t.Context(), writerFunc(func(p []byte) (int, error) {
		t.Error("a refused reopen published URLs", name)
		return len(p), nil
	}))
	if err == nil || errors.Is(err, ErrPairAttempt) {
		t.Fatal("expected a refusal", name, err)
	}
	if left, err := os.ReadDir(r.temp); err != nil || len(left) != 0 {
		t.Fatal("a refusal copied the disk", name, len(left), err)
	}
	if !maps.Equal(r.evidence(t), before) {
		t.Fatal("a refusal changed the files", name)
	}
	return err
}

// keep returns a function that restores the bytes of every file of the pair.
func (r *pairReopening) keep(t *testing.T, idle bool) (restore func(*testing.T)) {
	t.Helper()
	saved := map[string][]byte{}
	for _, name := range pairJournal(idle) {
		saved[filepath.Join(r.journal, name)] = nil
	}
	saved[r.prepared.path(1, pairState)] = nil
	for path := range saved {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		saved[path] = data
	}
	return func(t *testing.T) {
		t.Helper()
		for _, path := range []string{r.journal, r.prepared.path(1, pairState)} {
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(r.journal, 0700); err != nil {
			t.Fatal(err)
		}
		for path, data := range saved {
			writeTrialFile(t, path, data)
		}
	}
}

// damagePairFile changes one byte that the host can check without a guest. In a
// claim, a record or the disk that is any byte. A receipt also has the digests
// of the values, and only the guest can refuse another valid digest there. So
// this puts another valid digest of the disk in the receipt.
func damagePairFile(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	changed := bytes.Clone(data)
	if name != pairReceiptFile && name != pairIdleReceiptFile {
		changed[len(changed)/2] ^= 1
		return changed
	}
	field := []byte(`"disk_sha256": "`)
	if bytes.Count(data, field) != 1 {
		t.Fatal("expected one disk digest in the receipt")
	}
	digit := &changed[bytes.Index(data, field)+len(field)]
	if *digit == '0' {
		*digit = '1'
	} else {
		*digit = '0'
	}
	return changed
}

// receiptValues returns both value digests of a receipt of either form.
func receiptValues(t *testing.T, receipt []byte) [2]string {
	t.Helper()
	var saved pairReceipt
	if json.Unmarshal(receipt, &saved) != nil {
		t.Fatal("cannot read the receipt")
	}
	return saved.Values
}

// wrongSecondValue puts another valid digest in place of the second one and
// keeps every other byte. No check before the boot can notice that. No message
// includes a digest.
func wrongSecondValue(t *testing.T, receipt []byte) []byte {
	t.Helper()
	values, wrong := receiptValues(t, receipt), digest([]byte("another value"))
	if slices.Contains(values[:], wrong) || bytes.Count(receipt, []byte(values[1])) != 1 {
		t.Fatal("cannot replace the second value digest")
	}
	return bytes.Replace(receipt, []byte(values[1]), []byte(wrong), 1)
}

func TestPairReopenRefusals(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	must := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Run("inputs", func(t *testing.T) {
		r := newPairReopening(t, bundle, kernel, false)
		other := newPairInputs(t)
		a, b := r.inputs[0], r.inputs[1]
		for name, inputs := range map[string][2]PairInput{
			"swapped":         {b, a},
			"one project":     {a, a},
			"crossed states":  {{a.Root, b.State}, {b.Root, a.State}},
			"unused":          other,
			"unused second":   {a, other[1]},
			"unused first":    {other[0], b},
			"unclean state":   {a, {b.Root, b.State + "/."}},
			"relative root":   {{"first", a.State}, b},
			"missing journal": {a, {b.Root, filepath.Join(b.State, "missing")}},
		} {
			bad := *r
			bad.inputs = inputs
			bad.refuse(t, name)
		}
		for name, change := range map[string]func(*pairReopening){
			"no kernel":       func(r *pairReopening) { r.kernel = "" },
			"wrong kernel":    func(r *pairReopening) { r.kernel = physicalTemp(t) },
			"wrong bundle":    func(r *pairReopening) { r.bundle = physicalTemp(t) },
			"bundle in state": func(r *pairReopening) { r.bundle = b.State },
		} {
			bad := *r
			change(&bad)
			bad.refuse(t, name)
		}
		for _, in := range r.inputs {
			for name, text := range map[string]string{".git/HEAD": "ref: refs/heads/topic\n", "compose.yaml": "services: {}\n"} {
				path := filepath.Join(in.Root, name)
				_, undo := keepFile(t, path)
				writePairFile(t, path, text)
				r.refuse(t, "changed "+name)
				undo()
			}
		}
		r.verified(t)
	})

	for _, form := range []string{"plain", "idle"} {
		idle := form == "idle"
		t.Run("files_"+form, func(t *testing.T) {
			r := newPairReopening(t, bundle, kernel, idle)
			reset := r.keep(t, idle)
			outside := physicalTemp(t)
			paths := []string{r.prepared.path(1, pairState)}
			for _, name := range pairJournal(idle) {
				paths = append(paths, filepath.Join(r.journal, name))
			}
			for i, path := range paths {
				name := filepath.Base(path)
				data, err := os.ReadFile(path)
				must(t, err)
				writeTrialFile(t, path, damagePairFile(t, name, data))
				r.refuse(t, "changed "+name)
				writeTrialFile(t, path, data[:len(data)-1])
				r.refuse(t, "truncated "+name)
				must(t, os.Remove(path))
				r.refuse(t, "missing "+name)
				reset(t)
				must(t, os.Chmod(path, 0640))
				r.refuse(t, "shared "+name)
				must(t, os.Chmod(path, 0600))
				aside := filepath.Join(outside, string(rune('a'+i)))
				must(t, os.Link(path, aside))
				r.refuse(t, "second link to "+name)
				must(t, os.Remove(path))
				must(t, os.Symlink(aside, path))
				r.refuse(t, "symlink to "+name)
				reset(t)
			}

			// Neither an unfinished step nor the receipt of the other form may
			// stand beside the right files.
			for _, name := range []string{"pending", ".tmp-1", ".disk-1", "volume-00000003", pairJournal(!idle)[1]} {
				writeTrialFile(t, filepath.Join(r.journal, name), nil)
				r.refuse(t, "extra "+name)
				reset(t)
			}
			must(t, os.Mkdir(filepath.Join(r.journal, "boot"), 0700))
			r.refuse(t, "boot files")
			reset(t)
			for i := range r.inputs {
				path := r.prepared.path(i, "guest-cycle")
				must(t, os.Mkdir(path, 0700))
				r.refuse(t, "other trial")
				must(t, os.Remove(path))
			}
			for _, dir := range []string{r.journal, r.inputs[0].State, r.inputs[1].State, r.prepared.path(0, ""), r.prepared.path(1, "")} {
				undo := sharePairDir(t, dir)
				r.refuse(t, "shared directory")
				undo()
			}
			moved := filepath.Join(outside, "journal")
			must(t, os.Rename(r.journal, moved))
			must(t, os.Symlink(moved, r.journal))
			r.refuse(t, "linked journal")
			reset(t)
			r.verified(t)
		})
	}

	t.Run("claims", func(t *testing.T) {
		r := newPairReopening(t, bundle, kernel, false)
		reset := r.keep(t, false)
		first, second := r.prepared.apps[0].manifestHash, r.prepared.apps[1].manifestHash
		claim := func(lines ...string) string { return strings.Join(lines, "\n") + "\n" }
		const version = "stackfork/pair-claim/v1"
		token := strings.Repeat("0a", 16)
		// The same wrong text in both places.
		for name, text := range map[string]string{
			"order":        claim(version, second, first, token),
			"one manifest": claim(version, first, first, token),
			"version":      claim("stackfork/pair-claim/v2", first, second, token),
			"short token":  claim(version, first, second, token[2:]),
			"long token":   claim(version, first, second, token+"0a"),
			"upper token":  claim(version, first, second, strings.ToUpper(token)),
			"other token":  claim(version, first, second, strings.Repeat("0g", 16)),
			"no token":     claim(version, first, second),
			"extra line":   claim(version, first, second, token, ""),
			"no newline":   strings.TrimSuffix(claim(version, first, second, token), "\n"),
			"empty":        "",
		} {
			writePairFile(t, filepath.Join(r.journal, pairClaimFile), text)
			writePairFile(t, r.prepared.path(1, pairState), text)
			r.refuse(t, name)
		}
		reset(t)
		// Two valid claims of different trials.
		writePairFile(t, r.prepared.path(1, pairState), claim(version, first, second, token))
		r.refuse(t, "another trial")
	})

	t.Run("receipts", func(t *testing.T) {
		zero, short := strings.Repeat("0", 64), strings.Repeat("a", 62)
		for _, idle := range []bool{false, true} {
			r := newPairReopening(t, bundle, kernel, idle)
			path := filepath.Join(r.journal, pairJournal(idle)[1])
			data, err := os.ReadFile(path)
			must(t, err)
			for name, edit := range map[string]func(*pairIdleReceipt){
				"version":        func(p *pairIdleReceipt) { p.Version = 2 },
				"manifest order": func(p *pairIdleReceipt) { slices.Reverse(p.Manifests[:]) },
				"one manifest":   func(p *pairIdleReceipt) { p.Manifests[1] = p.Manifests[0] },
				"equal values":   func(p *pairIdleReceipt) { p.Values[1] = p.Values[0] },
				"zero value":     func(p *pairIdleReceipt) { p.Values[1] = zero },
				"short value":    func(p *pairIdleReceipt) { p.Values[0] = short },
				"upper value":    func(p *pairIdleReceipt) { p.Values[0] = strings.ToUpper(p.Values[0]) },
				"no value":       func(p *pairIdleReceipt) { p.Values[0] = "" },
				"disk size":      func(p *pairIdleReceipt) { p.DiskSize++ },
				"disk digest":    func(p *pairIdleReceipt) { p.DiskSHA256 = p.Values[0] },
				"generations":    func(p *pairIdleReceipt) { p.Generations = [2]uint64{4, 5} },
			} {
				var receipt pairIdleReceipt
				must(t, json.Unmarshal(data, &receipt))
				edit(&receipt)
				var changed any = receipt
				if !idle {
					if name == "generations" {
						continue
					}
					changed = receipt.pairReceipt
				}
				must(t, state.WritePrivate(path, changed))
				r.refuse(t, name)
			}
			var compact bytes.Buffer
			must(t, json.Compact(&compact, data))
			for name, text := range map[string][]byte{
				"compact":   compact.Bytes(),
				"trailing":  append(bytes.Clone(data), '\n'),
				"twice":     append(bytes.Clone(data), data...),
				"repeated":  bytes.Replace(data, []byte("{\n"), []byte("{\n  \"version\": 1,\n"), 1),
				"new field": bytes.Replace(data, []byte("{\n"), []byte("{\n  \"other\": 1,\n"), 1),
				"null":      []byte("null\n"),
			} {
				writeTrialFile(t, path, text)
				r.refuse(t, name)
			}
			// The receipt of one form under the name of the other one.
			must(t, os.Remove(path))
			writeTrialFile(t, filepath.Join(r.journal, pairJournal(!idle)[1]), data)
			r.refuse(t, "other form")
		}
	})

	t.Run("records", func(t *testing.T) {
		launch := []recovery.Phase{recovery.Starting, recovery.Ready, recovery.Stopped}
		for _, idle := range []bool{false, true} {
			r := newPairReopening(t, bundle, kernel, idle)
			reset := r.keep(t, idle)
			for i, generation := range pairGenerations(idle) {
				key := recovery.Key{Project: r.prepared.owner(i), Volume: uint32(i + 1)}
				peer := recovery.Key{Project: r.prepared.owner(1 - i), Volume: uint32(i + 1)}
				done := slices.Repeat(launch, int(generation)-1)
				for _, tc := range []struct {
					name   string
					key    recovery.Key
					phases []recovery.Phase
				}{
					{"earlier", key, done[len(launch):]},
					{"later", key, slices.Concat(done, launch)},
					{"starting", key, done[:len(done)-2]},
					{"ready", key, done[:len(done)-1]},
					{"sleeping", key, slices.Concat(done[:len(done)-1], []recovery.Phase{recovery.Sleeping})},
					{"other project", peer, done},
				} {
					dir := filepath.Join(physicalTemp(t), "journal")
					must(t, os.Mkdir(dir, 0700))
					store, err := recovery.Open(dir)
					must(t, err)
					record, err := store.Create(tc.key)
					must(t, err)
					for _, phase := range tc.phases {
						record, err = store.Update(record, phase)
						must(t, err)
					}
					must(t, store.Close())
					name := pairJournal(idle)[2+i]
					data, err := os.ReadFile(filepath.Join(dir, name))
					must(t, err)
					writeTrialFile(t, filepath.Join(r.journal, name), data)
					r.refuse(t, tc.name)
					reset(t)
				}
			}
		}
	})

	t.Run("lock", func(t *testing.T) {
		r := newPairReopening(t, bundle, kernel, false)
		store, err := recovery.OpenCommitted(r.journal)
		must(t, err)
		if err := r.refuse(t, "held lock"); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatal("expected a locked journal", err)
		}
		must(t, store.Close())
		r.verified(t)
	})

	t.Run("ports", func(t *testing.T) {
		r := newPairReopening(t, bundle, kernel, true)
		for i := range r.inputs {
			held, err := net.Listen("tcp4", pairHost(r.prepared.port(i)))
			must(t, err)
			busy := *r
			busy.reserve = reservePairPort
			busy.refuse(t, "busy port")
			must(t, held.Close())
			if ports.Listening(r.prepared.port(1 - i)) {
				t.Fatal("a refusal kept the other port")
			}
		}
		// These see a change made while the ports were taken.
		for name, change := range map[string]func(r *pairReopening) error{
			"replaced": func(r *pairReopening) error {
				return swapFile(filepath.Join(r.journal, pairDiskFile), filepath.Join(physicalTemp(t), "disk"))
			},
			"changed": func(r *pairReopening) error {
				return os.WriteFile(filepath.Join(r.inputs[0].Root, "compose.yaml"), []byte("services: {}\n"), 0600)
			},
		} {
			r := newPairReopening(t, bundle, kernel, true)
			late := *r
			late.power = func() (powerState, error) {
				t.Error("a changed pair reached the launcher", name)
				return steadyPower()
			}
			late.reserve = func(service forward.Service, port int) (pairPort, error) {
				if service == r.prepared.service(1) {
					if err := change(r); err != nil {
						return nil, err
					}
				}
				return r.reserve(service, port)
			}
			err := late.pairTrial.reopen(t.Context(), r.inputs, bundle, kernel, io.Discard)
			if !errors.Is(err, errPairEvidence) && !errors.Is(err, composeplan.ErrIdentity) {
				t.Fatal("expected a changed pair", name, err)
			}
			r.checkRemoved(t)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		r := newPairReopening(t, bundle, kernel, false)
		before := r.evidence(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := r.reopen(ctx, r.inputs, bundle, kernel, io.Discard); !errors.Is(err, context.Canceled) {
			t.Fatal("expected a cancellation", err)
		}
		r.checkRemoved(t)
		r.unchanged(t, before)
	})
}

// A guest that fails at any point ends the call. The saved pair stays usable.
func TestPairReopenGuestFailures(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	r := newPairReopening(t, bundle, kernel, true)
	before := r.evidence(t)
	for _, tc := range []struct {
		name, fault string
		verified    int   // replies before the failure, or -1 without URLs
		want        error // any failure if nil
	}{
		{"one_job", fakePairOneJob, -1, errPairJobs},
		{"crossed_value", fakePairCrossed, 0, errPairReply},
		{"stale_challenge", fakePairStale, 0, errPairReply},
		{"lost_job", fakePairLostJob, 0, errPairJobs},
		{"lost_reply", fakePairLostReply, 0, nil},
		{"unclean_end", fakePairUnclean, 2, nil},
		{"unwritten_copy", fakePairUnwritten, 2, recovery.ErrInvalid},
		{"replaced_copy", fakePairReplaced, 2, recovery.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setPairFault(t, kernel, tc.fault+"@pair-reopen-idle")
			r.start(t)
			if tc.verified >= 0 {
				urls := r.published(t)
				for _, url := range urls[:tc.verified] {
					url.expect(t, url.request(), pairVerifiedReply)
				}
				if tc.verified < len(urls) {
					// A lost guest can end the owner before it replies.
					next := urls[tc.verified]
					if got, _ := exchange(next.host, next.request()); got == pairVerifiedReply {
						t.Fatal("confirmed a failed visit")
					}
				}
			}
			if err := r.wait(t); err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a failed reopen", err, r.fault())
			}
			r.unchanged(t, before)
		})
	}
	setPairFault(t, kernel, "")
	r.verified(t)
	r.unchanged(t, before)

	// The receipt can only name the digests. The guest compares each of them with
	// the value on the copy, but only when a visit asks for it.
	t.Run("other_value", func(t *testing.T) {
		for _, idle := range []bool{false, true} {
			r := newPairReopening(t, bundle, kernel, idle)
			path := filepath.Join(r.journal, pairJournal(idle)[1])
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			values := receiptValues(t, data)
			swapped := strings.NewReplacer(values[0], values[1], values[1], values[0]).Replace(string(data))
			// verified is also the index of the visit that must fail.
			for verified, receipt := range [][]byte{[]byte(swapped), wrongSecondValue(t, data)} {
				writeTrialFile(t, path, receipt)
				before := r.evidence(t)
				r.start(t)
				urls := r.published(t)
				for _, url := range urls[:verified] {
					url.expect(t, url.request(), pairVerifiedReply)
				}
				next := urls[verified]
				if got, err := exchange(next.host, next.request()); got != demandFailed && got != "" {
					t.Fatal("unexpected reply to a visit with a wrong digest", idle, verified, len(got), err)
				}
				if err := r.wait(t); err == nil {
					t.Fatal("verified a wrong digest", idle, verified)
				}
				r.unchanged(t, before)
			}
			writeTrialFile(t, path, data)
			before := r.evidence(t)
			r.verified(t)
			r.unchanged(t, before)
		}
	})
}

// Everything on the host can also end a reopen. Only the changes that a case
// makes itself may stay.
func TestPairReopenInterrupted(t *testing.T) {
	bundle, kernel := fakePairBundle(t)
	t.Run("canceled_boot", func(t *testing.T) {
		setPairFault(t, kernel, fakePairHang+"@pair-reopen-plain")
		r := newPairReopening(t, bundle, kernel, false)
		before := r.evidence(t)
		r.start(t)
		limit := time.After(30 * time.Second)
		for len(pairBoots(t, r.temp)) == 0 {
			select {
			case <-r.done:
				t.Fatal("the reopen ended before the boot", r.err, r.fault())
			case <-limit:
				t.Fatal("the guest did not start")
			case <-time.After(5 * time.Millisecond):
			}
		}
		began := time.Now()
		r.cancel()
		if err := r.wait(t); err == nil {
			t.Fatal("expected a canceled reopen")
		}
		if elapsed := time.Since(began); elapsed > 5*time.Second {
			t.Fatal("the launcher outlived the cancellation", elapsed)
		}
		r.unchanged(t, before)
		setPairFault(t, kernel, "")
		r.verified(t)
		r.unchanged(t, before)
	})
	setPairFault(t, kernel, "")
	// first makes the first visit, so that the test can interrupt the second.
	first := func(t *testing.T, r *pairReopening) [2]*statusServer {
		t.Helper()
		r.start(t)
		urls := r.published(t)
		urls[0].expect(t, urls[0].request(), pairVerifiedReply)
		return urls
	}
	t.Run("canceled_visits", func(t *testing.T) {
		r := newPairReopening(t, bundle, kernel, true)
		before := r.evidence(t)
		first(t, r)
		r.cancel()
		if err := r.wait(t); !errors.Is(err, context.Canceled) {
			t.Fatal("expected a cancellation", err)
		}
		r.unchanged(t, before)
	})
	t.Run("expired_visits", func(t *testing.T) {
		r := newPairReopening(t, bundle, kernel, false)
		r.visits = 6 * time.Second
		before := r.evidence(t)
		first(t, r)
		if err := r.wait(t); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("expected the end of the visits", err)
		}
		r.unchanged(t, before)
	})
	t.Run("suspended", func(t *testing.T) {
		r := newPairReopening(t, bundle, kernel, false)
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
			t.Fatal("expected an interrupted reopen")
		}
		r.unchanged(t, before)
	})
	t.Run("lost_port", func(t *testing.T) {
		r := newPairReopening(t, bundle, kernel, false)
		reserve, lost := r.reserve, make(chan struct{})
		r.reserve = func(service forward.Service, port int) (pairPort, error) {
			p, err := reserve(service, port)
			if err != nil || service != r.prepared.service(1) {
				return p, err
			}
			return pairLostPort{p, lost}, nil
		}
		before := r.evidence(t)
		lose := sync.OnceFunc(func() { close(lost) })
		defer lose() // the reopen waits for this listener
		first(t, r)
		lose()
		if err := r.wait(t); !errors.Is(err, net.ErrClosed) {
			t.Fatal("expected a lost port", err)
		}
		r.unchanged(t, before)
	})

	// The guest still has the right value, but the source is another one.
	for name, change := range map[string]func(r *pairReopening, aside string) error{
		"replaced_disk": func(r *pairReopening, aside string) error {
			return swapFile(filepath.Join(r.journal, pairDiskFile), aside)
		},
		"replaced_receipt": func(r *pairReopening, aside string) error {
			return swapFile(filepath.Join(r.journal, pairReceiptFile), aside)
		},
		"changed_checkout": func(r *pairReopening, _ string) error {
			return os.WriteFile(filepath.Join(r.inputs[0].Root, "compose.yaml"), []byte("services: {}\n"), 0600)
		},
		"pending_update": func(r *pairReopening, _ string) error {
			return os.WriteFile(filepath.Join(r.journal, "pending"), nil, 0600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPairReopening(t, bundle, kernel, false)
			urls := first(t, r)
			if err := change(r, filepath.Join(physicalTemp(t), "aside")); err != nil {
				t.Fatal(err)
			}
			after := r.evidence(t)
			urls[1].expect(t, urls[1].request(), demandFailed)
			if err := r.wait(t); err == nil {
				t.Fatal("verified a changed pair")
			}
			r.unchanged(t, after)
		})
	}
}

// Each phase of a reopen follows exactly one finished form and serves both
// projects without a sleep or a withdrawal.
func TestPairReopenPhase(t *testing.T) {
	want := map[string][2]uint64{probe.PairReopen: {5, 5}, probe.PairReopenIdle: {6, 5}}
	for phase, valid := range want {
		if !probe.Reopens(phase) || !probe.PairRoutes(phase) || probe.WakeTarget(phase) != -1 || probe.Withdrawn(phase) != -1 {
			t.Fatal("wrong profile of a reopen", phase)
		}
		if valid != [2]uint64{pairGenerations(phase == probe.PairReopenIdle)[0] + 1, pairGenerations(phase == probe.PairReopenIdle)[1] + 1} {
			t.Fatal("a reopen does not follow its trial", phase)
		}
		for first := uint64(1); first <= 11; first++ {
			for second := uint64(1); second <= 11; second++ {
				owners := pairOwners(first)
				owners[1].Generation = second
				data, err := binary.Append(nil, binary.BigEndian, owners)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := probe.DecodePair(phase, data); (err == nil) != (valid == [2]uint64{first, second}) {
					t.Fatal("wrong generations for a reopen", phase, first, second, err)
				}
			}
		}
	}
	for _, phase := range []string{
		probe.PairCreate, probe.PairResume, probe.PairHTTP, probe.PairIdle, probe.PairConcurrent, probe.PairStopMain,
		probe.PairStopTopic, probe.PairWakeMain, probe.PairWakeTopic, probe.PairVerify, "",
	} {
		if probe.Reopens(phase) {
			t.Error("another phase reads a copy", phase)
		}
		// The launcher looks for the name in the console output.
		for reopen := range want {
			if phase != "" && strings.Contains(reopen, phase) {
				t.Error("the name of a reopen contains another phase", phase)
			}
		}
	}
}
