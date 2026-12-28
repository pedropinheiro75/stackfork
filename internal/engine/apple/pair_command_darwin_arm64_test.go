package apple

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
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

// Shell steps with the exact lines of the real helper. Every script has urls
// and project set. Its own directory is the private copy.
const (
	pairScriptClaim = `/bin/mkdir "$project/guest-pair"`
	pairScriptURLs  = `printf '%s' "$urls"`
	pairScriptDone  = `printf 'both saved values verified after a cold restart\n'`
	pairScriptIdle  = `printf 'both saved values verified after an idle wake\n'`
	pairScriptSave  = `printf 'both saved values verified before the first visit\n'`
	pairScriptAgain = `printf 'both saved values verified on a private copy\n'`
	pairScriptServe = `printf 'both saved values verified on 3 visits\n'`
	pairScriptWarm  = `printf 'both saved values verified on 3 visits in a warm session\n'`
)

// newPairCheckout writes a synthetic main checkout of the pinned API sample.
func newPairCheckout(t *testing.T, root string) {
	t.Helper()
	source, err := os.ReadFile("../composeplan/testdata/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	writePairFile(t, filepath.Join(root, ".git", "HEAD"), "ref: refs/heads/main\n")
	writePairFile(t, filepath.Join(root, "compose.yaml"), string(source))
}

func writePairFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func preparePairSample(t *testing.T, root string) string {
	t.Helper()
	base, err := PrepareSample(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	return base
}

// newPairInputs prepares two checkouts with different saved ports.
func newPairInputs(t *testing.T) [2]PairInput {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var inputs [2]PairInput
	for i, name := range []string{"first", "second"} {
		inputs[i].Root = filepath.Join(dir, name)
		newPairCheckout(t, inputs[i].Root)
	}
	inputs[0].State = preparePairSample(t, inputs[0].Root)
	port, err := CheckPrepared(inputs[0].Root, inputs[0].State)
	if err != nil {
		t.Fatal(err)
	}
	// Two project names can lead to one port. Only a busy one gives the next
	// preparation another.
	held, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	inputs[1].State = preparePairSample(t, inputs[1].Root)
	return inputs
}

// pairFiles describes both checkouts and both state directories.
func pairFiles(t *testing.T, inputs [2]PairInput) string {
	t.Helper()
	var out strings.Builder
	for _, in := range inputs {
		for _, dir := range []string{in.Root, in.State} {
			err := filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
				if err != nil {
					return err
				}
				info, err := entry.Info()
				if err != nil {
					return err
				}
				fmt.Fprint(&out, path, info.Mode(), info.ModTime().UnixNano())
				if info.Mode().IsRegular() {
					data, err := os.ReadFile(path)
					if err != nil {
						return err
					}
					fmt.Fprint(&out, digest(data))
				}
				fmt.Fprintln(&out)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	return out.String()
}

// pairCall runs the parent with a shell script in place of the helper.
type pairCall struct {
	pairCommand
	ctx                  context.Context
	inputs               [2]PairInput
	bundle, boot         string
	seen, staged, script string
	sink                 *commandSink
	prepared             preparedPair
}

func newPairCall(t *testing.T, script string) *pairCall {
	t.Helper()
	t.Setenv("STACKFORK_TEST_CANARY", "private")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c := &pairCall{
		ctx: t.Context(), inputs: newPairInputs(t), script: script,
		bundle: filepath.Join(dir, "bundle"), boot: filepath.Join(dir, "boot"), seen: filepath.Join(dir, "seen"),
		sink: &commandSink{lines: make(chan string, 4)},
	}
	for _, path := range []string{c.bundle, c.boot, c.seen} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if c.prepared, err = readPair(c.inputs); err != nil {
		t.Fatal(err)
	}
	c.pairCommand = pairCommand{limit: time.Minute, stop: 5 * time.Second, print: time.Minute, stage: func(_, staged string, _ [32]byte) error {
		c.staged = staged
		header := fmt.Sprintf("#!/bin/sh\nseen='%s'\nproject='%s'\nurls='%s'\n", c.seen, c.prepared.path(0, ""), c.published())
		// Append, so that a second call would show.
		header += "printf '%s\\n' \"$@\" >>\"$seen/args\"\n"
		header += "[ -z \"${STACKFORK_TEST_CANARY+set}\" ] && [ -p /dev/fd/3 ] || exit 9\n"
		return os.WriteFile(filepath.Join(staged, probeCommand), []byte(header+c.script+"\n"), 0500)
	}}
	return c
}

// urls spells out both lines with these repeated digits as private paths.
func (c *pairCall) urls(first, second string) string {
	return fmt.Sprintf("http://127.0.0.1:%d/%s\nhttp://127.0.0.1:%d/%s\n",
		c.prepared.port(0), strings.Repeat(first, 32), c.prepared.port(1), strings.Repeat(second, 32))
}

// published is the only valid publication of the trial that c runs.
func (c *pairCall) published() string {
	lines := c.urls("a", "b")
	if c.idle {
		lines += fmt.Sprintf("http://127.0.0.1:%d/%s\n", c.prepared.port(0), strings.Repeat("c", 32))
	}
	return lines
}

func (c *pairCall) call() error {
	return c.run(c.ctx, c.inputs, c.bundle, [32]byte{}, c.boot, c.sink)
}

func (c *pairCall) checkRemoved(t *testing.T) {
	t.Helper()
	if c.staged == "" {
		return
	}
	if _, err := os.Lstat(c.staged); !os.IsNotExist(err) {
		t.Error("kept the private copy", err)
	}
}

// checkCalled requires one call with exactly the paths of both projects.
func (c *pairCall) checkCalled(t *testing.T) {
	t.Helper()
	verb := "pair-owned"
	if c.idle {
		verb = "pair-idle-owned"
	}
	if c.save {
		verb = "pair-save-owned"
	}
	if c.reopen {
		verb = "pair-reopen-owned"
	}
	if c.verify {
		verb = "pair-verify-owned"
	}
	args := []string{verb}
	if c.turns != 0 {
		args = []string{"pair-serve-owned", "-visits", strconv.Itoa(c.turns)}
	}
	if c.warm {
		args[0] = "pair-warm-owned"
	}
	args = append(args, "-boot-inputs", c.boot, c.inputs[0].Root, c.inputs[0].State, c.inputs[1].Root, c.inputs[1].State)
	want := strings.Join(args, "\n") + "\n"
	if got, err := os.ReadFile(filepath.Join(c.seen, "args")); err != nil || string(got) != want {
		t.Errorf("helper arguments: %q %v", got, err)
	}
	c.checkRemoved(t)
}

func TestPairCommand(t *testing.T) {
	const good = pairScriptClaim + "; " + pairScriptURLs + "; " + pairScriptDone
	for _, tc := range []struct {
		name, script string
		want         error
		published    bool
	}{
		{"verified", good, nil, true},
		{"split_lines", pairScriptClaim + `; printf '%s' "${urls%b*}"; /bin/sleep 0.1; printf 'b\n'; ` + pairScriptDone, nil, true},
		{"no_result", pairScriptClaim + "; " + pairScriptURLs, ErrPairAttempt, true},
		{"failed", good + "; exit 1", ErrPairAttempt, true},
		{"killed", good + "; kill -KILL $$", ErrPairAttempt, true},
		{"extra_output", good + "; printf x", ErrPairAttempt, true},
		{"long_output", good + "; /usr/bin/head -c 4194304 /dev/zero", ErrPairAttempt, true},
		{"diagnostics", good + "; printf x >&2", ErrPairAttempt, true},
		{"one_url", pairScriptClaim + `; printf '%s\n' "${urls%%b*}" | /usr/bin/head -n 1; ` + pairScriptDone, ErrPairAttempt, false},
		{"result_only", pairScriptClaim + "; " + pairScriptDone, ErrPairAttempt, false},
		{"silent", pairScriptClaim, ErrPairAttempt, false},
		// Without its own files the helper cannot have used a preparation.
		{"refused", `printf 'guest pair refused\n' >&2; exit 1`, ErrPairRefused, false},
		{"older_helper", `printf 'usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR\n' >&2; exit 2`, ErrPairRefused, false},
		{"claimed_then_refused", pairScriptClaim + `; printf 'guest pair refused\n' >&2; exit 1`, ErrPairAttempt, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newPairCall(t, tc.script)
			if err := c.call(); err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			c.checkCalled(t)
			if (len(c.sink.lines) == 1) != tc.published || tc.published && <-c.sink.lines != c.urls("a", "b") {
				t.Fatal("unexpected publication", len(c.sink.lines))
			}
			if c.prepared.current() != nil {
				t.Fatal("the call changed a preparation")
			}
		})
	}

	t.Run("crossed_urls", func(t *testing.T) {
		c := newPairCall(t, "")
		other := *c
		other.prepared.apps[0], other.prepared.apps[1] = c.prepared.apps[1], c.prepared.apps[0]
		for name, urls := range map[string]string{
			"order":  other.urls("a", "b"),
			"path":   c.urls("a", "a"),
			"upper":  c.urls("A", "B"),
			"origin": strings.ReplaceAll(c.urls("a", "b"), "127.0.0.1", "localhost"),
		} {
			c.script = "printf '%s' '" + urls + "'; " + pairScriptDone
			if err := c.call(); err != ErrPairRefused || len(c.sink.lines) != 0 {
				t.Error("published a wrong pair", name, err, len(c.sink.lines))
			}
			c.checkRemoved(t)
		}
	})
}

// The idle trial has its own command, a third URL and another last line. The
// output of the other trial never confirms it.
func TestPairIdleCommand(t *testing.T) {
	const good = pairScriptClaim + "; " + pairScriptURLs + "; " + pairScriptIdle
	repeat := func(third string) string {
		return `printf '%s' "${urls%c*}" | /usr/bin/tr c ` + third + `; printf '` + third + `\n'; ` + pairScriptIdle
	}
	for _, tc := range []struct {
		name, script string
		want         error
		published    bool
	}{
		{"verified", good, nil, true},
		{"failed", good + "; exit 1", ErrPairAttempt, true},
		{"extra_output", good + "; printf x", ErrPairAttempt, true},
		{"no_result", pairScriptClaim + "; " + pairScriptURLs, ErrPairAttempt, true},
		{"other_result", pairScriptClaim + "; " + pairScriptURLs + "; " + pairScriptDone, ErrPairAttempt, true},
		{"two_urls", pairScriptClaim + `; printf '%s\n' "$urls" | /usr/bin/head -n 2; ` + pairScriptIdle, ErrPairAttempt, false},
		{"first_path_again", repeat("a"), ErrPairRefused, false},
		{"second_path_again", repeat("b"), ErrPairRefused, false},
		{"older_helper", `printf 'usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR\n' >&2; exit 2`, ErrPairRefused, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newPairCall(t, tc.script)
			c.idle = true
			if err := c.call(); err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			c.checkCalled(t)
			if (len(c.sink.lines) == 1) != tc.published || tc.published && <-c.sink.lines != c.published() {
				t.Fatal("unexpected publication", len(c.sink.lines))
			}
			if c.prepared.current() != nil {
				t.Fatal("the call changed a preparation")
			}
		})
	}
}

// A save has its own command and prints one line. It publishes nothing, and no
// output of another form confirms it.
func TestPairSaveCommand(t *testing.T) {
	const good = pairScriptClaim + "; " + pairScriptSave
	for _, tc := range []struct {
		name, script string
		want         error
	}{
		{"verified", good, nil},
		{"failed", good + "; exit 1", ErrPairAttempt},
		{"killed", good + "; kill -KILL $$", ErrPairAttempt},
		{"no_result", pairScriptClaim, ErrPairAttempt},
		{"unfinished_line", pairScriptClaim + `; printf 'both saved values verified before the first visit'`, ErrPairAttempt},
		{"extra_output", good + "; printf x", ErrPairAttempt},
		{"second_result", good + "; " + pairScriptSave, ErrPairAttempt},
		{"diagnostics", good + "; printf x >&2", ErrPairAttempt},
		{"urls", pairScriptClaim + "; " + pairScriptURLs + "; " + pairScriptSave, ErrPairAttempt},
		{"trial_result", pairScriptClaim + "; " + pairScriptDone, ErrPairAttempt},
		{"refused", `printf 'guest pair refused\n' >&2; exit 1`, ErrPairRefused},
		{"older_helper", `printf 'usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR\n' >&2; exit 2`, ErrPairRefused},
		{"claimed_then_refused", pairScriptClaim + `; printf 'guest pair refused\n' >&2; exit 1`, ErrPairAttempt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newPairCall(t, tc.script)
			c.save = true
			if err := c.call(); err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			c.checkCalled(t)
			if len(c.sink.lines) != 0 {
				t.Fatal("published output of the helper", len(c.sink.lines))
			}
			if c.prepared.current() != nil {
				t.Fatal("the call changed a preparation")
			}
		})
	}

	// The line comes last, when the helper and its private copy are gone.
	for _, name := range []string{"confirmed", "unprinted"} {
		t.Run(name, func(t *testing.T) {
			c := newPairCall(t, good)
			c.save = true
			var want error
			c.sink.after = func(n int) (int, error) {
				if _, err := os.Lstat(c.staged); !os.IsNotExist(err) {
					t.Error("printed the result before the cleanup", err)
				}
				if name == "unprinted" {
					return 0, errors.New("closed output")
				}
				return n, nil
			}
			if name == "unprinted" {
				want = ErrPairUnprinted
			}
			if err := c.confirm(c.ctx, c.inputs, c.bundle, [32]byte{}, c.boot, c.sink); err != want {
				t.Fatalf("got %v, want %v", err, want)
			}
			c.checkCalled(t)
			if len(c.sink.lines) != 1 || <-c.sink.lines != "both saved values verified before the first visit\n" {
				t.Fatal("unexpected output of a save")
			}
		})
	}

	// The files decide whether an interrupted save used the preparations.
	const wait = `; printf x >"$seen/ready"
i=0; while [ "$i" -lt 400 ]; do /bin/sleep 0.05; i=$((i+1)); done`
	for _, tc := range []struct {
		name, script string
		deadline     bool
		want         error
	}{
		{"canceled_before_claim", "true", false, ErrPairRefused},
		{"canceled", pairScriptClaim, false, ErrPairAttempt},
		{"deadline", pairScriptClaim, true, ErrPairAttempt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newPairCall(t, `trap 'printf x >>"$seen/ended"; exit 1' INT; `+tc.script+wait)
			c.save = true
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.ctx = ctx
			if tc.deadline {
				c.limit = 2 * time.Second
			} else {
				go func() {
					for ctx.Err() == nil {
						if _, err := os.Lstat(filepath.Join(c.seen, "ready")); err == nil {
							cancel()
						}
						time.Sleep(5 * time.Millisecond)
					}
				}()
			}
			if err := c.call(); err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if ended, err := os.ReadFile(filepath.Join(c.seen, "ended")); err != nil || string(ended) != "x" {
				t.Fatal("expected one interrupt", len(ended), err)
			}
			if len(c.sink.lines) != 0 {
				t.Fatal("published an interrupted save", len(c.sink.lines))
			}
			c.checkCalled(t)
		})
	}
}

// savePair writes the files of a finished trial without a guest. The disk has
// the layout of the fake guest, so that one can boot a copy of it.
func savePair(t *testing.T, p preparedPair, idle bool) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	journal := p.path(0, pairState)
	must(os.Mkdir(journal, 0700))
	claim := p.claimText(strings.Repeat("0f", 16))
	writePairFile(t, filepath.Join(journal, "claim"), claim)
	writePairFile(t, p.path(1, pairState), claim)

	store, err := recovery.Open(journal)
	must(err)
	generations := pairGenerations(idle)
	disk := make([]byte, 32<<20)
	var values [2][32]byte
	for i, generation := range generations {
		record, err := store.Create(recovery.Key{Project: p.owner(i), Volume: uint32(i + 1)})
		must(err)
		for record.Generation < generation {
			for _, phase := range []recovery.Phase{recovery.Starting, recovery.Ready, recovery.Stopped} {
				record, err = store.Update(record, phase)
				must(err)
			}
		}
		owner, saved := p.owner(i), disk[4096+44*i:]
		copy(saved, owner[:])
		binary.BigEndian.PutUint32(saved[32:], uint32(i+1))
		binary.BigEndian.PutUint64(saved[36:], generation)
		value := strings.Repeat(string(rune('a'+i)), 32)
		copy(disk[8192+32*i:], value)
		values[i] = sha256.Sum256([]byte(value))
	}
	must(store.Close())
	writePairFile(t, filepath.Join(journal, "volume.img"), string(disk))
	name := "verified.json"
	if idle {
		name = "idle-verified.json"
	}
	identity := recovery.Disk{Size: int64(len(disk)), SHA256: sha256.Sum256(disk)}
	must(state.WritePrivate(filepath.Join(journal, name), p.receipt(idle, generations, values, identity)))
}

// newPairReopenCall is a parent for a finished pair of one form.
func newPairReopenCall(t *testing.T, script string, idle bool) *pairCall {
	t.Helper()
	c := newPairCall(t, script)
	savePair(t, c.prepared, idle)
	c.reopen = true
	return c
}

// A reopen finds out the form by itself and leaves both of them usable.
func TestPairReopenCommand(t *testing.T) {
	const good = pairScriptURLs + "; " + pairScriptAgain
	const change = `printf x >"$project/guest-pair/other"; `
	for _, tc := range []struct {
		name, script string
		want         error
		published    bool
	}{
		{"verified", good, nil, true},
		{"failed", good + "; exit 1", ErrPairNotReopened, true},
		{"killed", good + "; kill -KILL $$", ErrPairNotReopened, true},
		{"extra_output", good + "; printf x", ErrPairNotReopened, true},
		{"diagnostics", good + "; printf x >&2", ErrPairNotReopened, true},
		{"no_result", pairScriptURLs, ErrPairNotReopened, true},
		{"trial_result", pairScriptURLs + "; " + pairScriptDone, ErrPairNotReopened, true},
		{"result_only", pairScriptAgain, ErrPairNotReopened, false},
		{"refused", `printf 'guest pair not reopened\n' >&2; exit 1`, ErrPairNotReopened, false},
		{"older_helper", `printf 'usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR\n' >&2; exit 2`, ErrPairNotReopened, false},
		// Nobody may see the URLs of another snapshot.
		{"changed", change + good, ErrPairChanged, false},
		{"changed_and_failed", change + "exit 1", ErrPairChanged, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, idle := range []bool{false, true} {
				c := newPairReopenCall(t, tc.script, idle)
				before := pairFiles(t, c.inputs)
				if err := c.call(); err != tc.want {
					t.Fatalf("idle %v: got %v, want %v", idle, err, tc.want)
				}
				c.checkCalled(t)
				if (len(c.sink.lines) == 1) != tc.published || tc.published && <-c.sink.lines != c.urls("a", "b") {
					t.Fatal("unexpected publication", idle, len(c.sink.lines))
				}
				if tc.want != ErrPairChanged && pairFiles(t, c.inputs) != before {
					t.Fatal("the call changed the saved pair", idle)
				}
			}
		})
	}

	// The helper waits here until the parent interrupts it.
	const wait = "; " + pairScriptURLs + `
i=0; while [ "$i" -lt 400 ]; do /bin/sleep 0.05; i=$((i+1)); done`
	receipt := func(c *pairCall, idle bool) string {
		return filepath.Join(c.prepared.path(0, pairState), pairJournal(idle)[1])
	}
	withheld := func(t *testing.T, c *pairCall) {
		t.Helper()
		if err := c.call(); err != ErrPairChanged {
			t.Fatal("expected a changed pair", err)
		}
		if len(c.sink.lines) != 0 {
			t.Fatal("published the URLs of a changed pair", len(c.sink.lines))
		}
		if ended, err := os.ReadFile(filepath.Join(c.seen, "ended")); err != nil || string(ended) != "x" {
			t.Fatal("expected one interrupt", len(ended), err)
		}
		c.checkCalled(t)
	}
	t.Run("replaced_receipt", func(t *testing.T) {
		for _, idle := range []bool{false, true} {
			c := newPairReopenCall(t, `trap 'printf x >>"$seen/ended"; exit 1' INT
for f in "$project"/guest-pair/*verified.json; do /bin/cp -p "$f" "$f.new" && /bin/mv "$f.new" "$f"; done`+wait, idle)
			path := receipt(c, idle)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			withheld(t, c)
			// The same bytes in another file are another snapshot.
			after, err := os.Lstat(path)
			if err != nil || os.SameFile(before, after) {
				t.Fatal("the helper did not replace the receipt", idle, err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != string(data) {
				t.Fatal("the new receipt has other bytes", idle, err)
			}
		}
	})
	t.Run("restored_receipt", func(t *testing.T) {
		for _, idle := range []bool{false, true} {
			c := newPairReopenCall(t, `trap '/bin/chmod 600 "$project"/guest-pair/*verified.json; printf x >>"$seen/ended"; exit 1' INT
/bin/chmod 640 "$project"/guest-pair/*verified.json`+wait, idle)
			before := pairFiles(t, c.inputs)
			// This check fails before the URLs and passes again after the exit.
			source, err := openPairSource(t.Context(), c.prepared)
			if err != nil {
				t.Fatal(err)
			}
			if err := source.close(); err != nil {
				t.Fatal(err)
			}
			withheld(t, c)
			if !source.unchanged() || pairFiles(t, c.inputs) != before {
				t.Fatal("the helper did not restore the receipt", idle)
			}
		}
	})
	// The helper succeeds, so only the last check can see this change.
	t.Run("changed_after_urls", func(t *testing.T) {
		for _, idle := range []bool{false, true} {
			c := newPairReopenCall(t, good, idle)
			c.sink.after = func(n int) (int, error) {
				if err := os.WriteFile(filepath.Join(c.prepared.path(0, pairState), "other"), nil, 0600); err != nil {
					return 0, err
				}
				return n, nil
			}
			if err := c.call(); err != ErrPairChanged {
				t.Fatal("expected a changed pair", idle, err)
			}
			if len(c.sink.lines) != 1 || <-c.sink.lines != c.urls("a", "b") {
				t.Fatal("unexpected publication", idle)
			}
			c.checkCalled(t)
		}
	})

	// The last check of the parent takes no lock, because the next reader may
	// already have it.
	t.Run("next_reader", func(t *testing.T) {
		c := newPairReopenCall(t, good, false)
		c.sink.after = func(n int) (int, error) {
			store, err := recovery.OpenCommitted(c.prepared.path(0, pairState))
			if err != nil {
				return 0, err
			}
			t.Cleanup(func() { store.Close() })
			return n, nil
		}
		if err := c.call(); err != nil {
			t.Fatal("another reader failed a finished reopen", err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		c := newPairReopenCall(t, `trap 'exit 1' INT; `+pairScriptURLs+`
i=0; while [ "$i" -lt 400 ]; do /bin/sleep 0.05; i=$((i+1)); done`, true)
		before := pairFiles(t, c.inputs)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.ctx = ctx
		c.sink.after = func(n int) (int, error) {
			cancel()
			return n, nil
		}
		if err := c.call(); err != ErrPairNotReopened {
			t.Fatal("expected an unconfirmed reopen", err)
		}
		c.checkCalled(t)
		if pairFiles(t, c.inputs) != before {
			t.Fatal("a canceled call changed the saved pair")
		}
	})
}

// A verification has its own command and prints one line. It publishes nothing, and
// the URLs of a reopen or the line of a save never confirm it. An older helper
// refuses it, and nothing else runs in its place.
func TestPairVerifyCommand(t *testing.T) {
	const change = `printf x >"$project/guest-pair/other"; `
	for _, tc := range []struct {
		name, script string
		want         error
	}{
		{"verified", pairScriptAgain, nil},
		{"failed", pairScriptAgain + "; exit 1", ErrPairNotReopened},
		{"killed", pairScriptAgain + "; kill -KILL $$", ErrPairNotReopened},
		{"no_result", "true", ErrPairNotReopened},
		{"unfinished_line", `printf 'both saved values verified on a private copy'`, ErrPairNotReopened},
		{"extra_output", pairScriptAgain + "; printf x", ErrPairNotReopened},
		{"second_result", pairScriptAgain + "; " + pairScriptAgain, ErrPairNotReopened},
		{"diagnostics", pairScriptAgain + "; printf x >&2", ErrPairNotReopened},
		{"urls", pairScriptURLs + "; " + pairScriptAgain, ErrPairNotReopened},
		{"save_result", pairScriptSave, ErrPairNotReopened},
		{"refused", `printf 'guest pair not verified\n' >&2; exit 1`, ErrPairNotReopened},
		{"older_helper", `printf 'usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR\n' >&2; exit 2`, ErrPairNotReopened},
		{"changed", change + pairScriptAgain, ErrPairChanged},
		{"changed_and_failed", change + "exit 1", ErrPairChanged},
		// The same bytes in another file are another snapshot.
		{"replaced_receipt", `for f in "$project"/guest-pair/*verified.json; do /bin/cp -p "$f" "$f.new" && /bin/mv "$f.new" "$f"; done; ` + pairScriptAgain, ErrPairChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, idle := range []bool{false, true} {
				c := newPairReopenCall(t, tc.script, idle)
				c.verify = true
				before := pairFiles(t, c.inputs)
				if err := c.call(); err != tc.want {
					t.Fatalf("idle %v: got %v, want %v", idle, err, tc.want)
				}
				c.checkCalled(t)
				if len(c.sink.lines) != 0 {
					t.Fatal("published output of the helper", idle, len(c.sink.lines))
				}
				if tc.want != ErrPairChanged && pairFiles(t, c.inputs) != before {
					t.Fatal("the call changed the saved pair", idle)
				}
			}
		})
	}

	// The line comes last, when the helper and its private copy are gone. A failed or
	// canceled write confirms nothing, even if the line came out.
	for _, name := range []string{"confirmed", "unprinted", "canceled_print"} {
		t.Run(name, func(t *testing.T) {
			c := newPairReopenCall(t, pairScriptAgain, false)
			c.verify = true
			before := pairFiles(t, c.inputs)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.ctx = ctx
			release := make(chan struct{})
			defer close(release)
			want := ErrPairNotReopened
			if name == "confirmed" {
				want = nil
			}
			c.sink.after = func(n int) (int, error) {
				if _, err := os.Lstat(c.staged); !os.IsNotExist(err) {
					t.Error("printed the result before the cleanup", err)
				}
				switch name {
				case "unprinted":
					return 0, errors.New("closed output")
				case "canceled_print":
					cancel()
					<-release // blocked until the call has returned
				}
				return n, nil
			}
			began := time.Now()
			if err := c.confirm(c.ctx, c.inputs, c.bundle, [32]byte{}, c.boot, c.sink); err != want {
				t.Fatalf("got %v, want %v", err, want)
			}
			// A blocked write has one minute here, so only the cancellation is faster.
			if elapsed := time.Since(began); elapsed > 45*time.Second {
				t.Fatal("the call waited for a blocked write", elapsed)
			}
			c.checkCalled(t)
			if len(c.sink.lines) != 1 || <-c.sink.lines != "both saved values verified on a private copy\n" {
				t.Fatal("unexpected output of a verification")
			}
			if pairFiles(t, c.inputs) != before {
				t.Fatal("the call changed the saved pair")
			}
		})
	}

	// The helper succeeds, but nobody can remove its copy. The error keeps that
	// warning and confirms nothing.
	t.Run("kept_copy", func(t *testing.T) {
		c := newPairReopenCall(t, "/bin/chmod 500 .; "+pairScriptAgain, false)
		c.verify = true
		t.Cleanup(func() {
			if c.staged != "" {
				os.Chmod(c.staged, 0700)
				os.RemoveAll(c.staged)
			}
		})
		before := pairFiles(t, c.inputs)
		err := c.confirm(c.ctx, c.inputs, c.bundle, [32]byte{}, c.boot, c.sink)
		if !errors.Is(err, ErrPairNotReopened) || !errors.Is(err, ErrPairLeftover) || errors.Is(err, ErrPairCleanup) {
			t.Fatal("expected an unconfirmed verification with a leftover", err)
		}
		if _, err := os.Lstat(c.staged); err != nil {
			t.Fatal("the error needs a copy that is still there", err)
		}
		if len(c.sink.lines) != 0 || pairFiles(t, c.inputs) != before {
			t.Fatal("the call published a line or changed the saved pair", len(c.sink.lines))
		}
	})

	for _, name := range []string{"canceled", "deadline"} {
		t.Run(name, func(t *testing.T) {
			c := newPairReopenCall(t, `trap 'printf x >>"$seen/ended"; exit 1' INT; printf x >"$seen/ready"
i=0; while [ "$i" -lt 400 ]; do /bin/sleep 0.05; i=$((i+1)); done`, true)
			c.verify = true
			before := pairFiles(t, c.inputs)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.ctx = ctx
			if name == "deadline" {
				c.limit = 2 * time.Second
			} else {
				go func() {
					for ctx.Err() == nil {
						if _, err := os.Lstat(filepath.Join(c.seen, "ready")); err == nil {
							cancel()
						}
						time.Sleep(5 * time.Millisecond)
					}
				}()
			}
			if err := c.call(); err != ErrPairNotReopened {
				t.Fatal("expected an unconfirmed verification", err)
			}
			if ended, err := os.ReadFile(filepath.Join(c.seen, "ended")); err != nil || string(ended) != "x" {
				t.Fatal("expected one interrupt", len(ended), err)
			}
			c.checkCalled(t)
			if len(c.sink.lines) != 0 || pairFiles(t, c.inputs) != before {
				t.Fatal("an interrupted call published a line or changed the saved pair", len(c.sink.lines))
			}
		})
	}
}

// The parent makes the checks of a reopen before the helper starts.
func TestPairVerifyCommandRefusals(t *testing.T) {
	journal := func(c *pairCall, name string) string { return filepath.Join(c.prepared.path(0, pairState), name) }
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, c *pairCall)
	}{
		{"unused", func(t *testing.T, c *pairCall) { c.inputs = newPairInputs(t) }},
		{"swapped", func(_ *testing.T, c *pairCall) { c.inputs[0], c.inputs[1] = c.inputs[1], c.inputs[0] }},
		{"unfinished", func(t *testing.T, c *pairCall) {
			if err := os.Remove(journal(c, "verified.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"pending", func(t *testing.T, c *pairCall) { writePairFile(t, journal(c, "pending"), "") }},
		{"changed_disk", func(t *testing.T, c *pairCall) {
			disk, err := os.OpenFile(journal(c, "volume.img"), os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer disk.Close()
			if _, err := disk.WriteAt([]byte("x"), 1<<20); err != nil {
				t.Fatal(err)
			}
		}},
		{"locked", func(t *testing.T, c *pairCall) {
			store, err := recovery.OpenCommitted(c.prepared.path(0, pairState))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { store.Close() })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newPairReopenCall(t, pairScriptAgain, false)
			c.verify = true
			tc.setup(t, c)
			before := pairFiles(t, c.inputs)
			if err := c.call(); err != ErrPairNotReopened {
				t.Fatal("expected a refusal before the start", err)
			}
			if files, err := os.ReadDir(c.seen); err != nil || len(files) != 0 || len(c.sink.lines) != 0 {
				t.Fatal("started the helper", len(files), err)
			}
			if pairFiles(t, c.inputs) != before {
				t.Fatal("a refusal changed the files")
			}
			c.checkRemoved(t)
		})
	}
}

// A serve has its own command, which also gets the number of visits. The result
// of another number or of a reopen never confirms it.
func TestPairDemandCommand(t *testing.T) {
	const good = pairScriptURLs + "; " + pairScriptServe
	const change = `printf x >"$project/guest-pair/other"; `
	for _, tc := range []struct {
		name, script string
		want         error
		published    bool
	}{
		{"verified", good, nil, true},
		{"failed", good + "; exit 1", ErrPairNotReopened, true},
		{"extra_output", good + "; printf x", ErrPairNotReopened, true},
		{"diagnostics", good + "; printf x >&2", ErrPairNotReopened, true},
		{"no_result", pairScriptURLs, ErrPairNotReopened, true},
		{"other_number", pairScriptURLs + `; printf 'both saved values verified on two visits\n'`, ErrPairNotReopened, true},
		{"reopen_result", pairScriptURLs + "; " + pairScriptAgain, ErrPairNotReopened, true},
		{"warm_result", pairScriptURLs + "; " + pairScriptWarm, ErrPairNotReopened, true},
		{"result_only", pairScriptServe, ErrPairNotReopened, false},
		{"older_helper", `printf 'usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR\n' >&2; exit 2`, ErrPairNotReopened, false},
		{"changed", change + good, ErrPairChanged, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, idle := range []bool{false, true} {
				c := newPairReopenCall(t, tc.script, idle)
				c.turns = 3
				before := pairFiles(t, c.inputs)
				if err := c.call(); err != tc.want {
					t.Fatalf("idle %v: got %v, want %v", idle, err, tc.want)
				}
				c.checkCalled(t)
				if (len(c.sink.lines) == 1) != tc.published || tc.published && <-c.sink.lines != c.urls("a", "b") {
					t.Fatal("unexpected publication", idle, len(c.sink.lines))
				}
				if tc.want != ErrPairChanged && pairFiles(t, c.inputs) != before {
					t.Fatal("the call changed the saved pair", idle)
				}
			}
		})
	}

	// Nobody has visited yet, so the helper only waits.
	t.Run("changed_while_waiting", func(t *testing.T) {
		c := newPairReopenCall(t, good, false)
		c.turns = 3
		c.sink.after = func(n int) (int, error) {
			return n, os.WriteFile(filepath.Join(c.prepared.path(0, pairState), "other"), nil, 0600)
		}
		if err := c.call(); err != ErrPairChanged {
			t.Fatal("expected a changed pair", err)
		}
		c.checkCalled(t)
	})
	t.Run("canceled", func(t *testing.T) {
		c := newPairReopenCall(t, `trap 'printf x >>"$seen/ended"; exit 1' INT; `+pairScriptURLs+`
i=0; while [ "$i" -lt 400 ]; do /bin/sleep 0.05; i=$((i+1)); done`, true)
		c.turns = 3
		before := pairFiles(t, c.inputs)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.ctx = ctx
		c.sink.after = func(n int) (int, error) {
			cancel()
			return n, nil
		}
		if err := c.call(); err != ErrPairNotReopened {
			t.Fatal("expected an unconfirmed serve", err)
		}
		if ended, err := os.ReadFile(filepath.Join(c.seen, "ended")); err != nil || string(ended) != "x" {
			t.Fatal("expected one interrupt", len(ended), err)
		}
		c.checkCalled(t)
		if pairFiles(t, c.inputs) != before {
			t.Fatal("a canceled call changed the saved pair")
		}
	})
}

// A warm session has its own command and its own last line, so neither an older
// helper nor a plain serve can stand in for it.
func TestPairWarmCommand(t *testing.T) {
	const good = pairScriptURLs + "; " + pairScriptWarm
	const change = `printf x >"$project/guest-pair/other"; `
	for _, tc := range []struct {
		name, script string
		want         error
		published    bool
	}{
		{"verified", good, nil, true},
		{"failed", good + "; exit 1", ErrPairNotReopened, true},
		{"extra_output", good + "; printf x", ErrPairNotReopened, true},
		{"diagnostics", good + "; printf x >&2", ErrPairNotReopened, true},
		{"no_result", pairScriptURLs, ErrPairNotReopened, true},
		{"other_number", pairScriptURLs + `; printf 'both saved values verified on two visits in a warm session\n'`, ErrPairNotReopened, true},
		{"serve_result", pairScriptURLs + "; " + pairScriptServe, ErrPairNotReopened, true},
		{"result_only", pairScriptWarm, ErrPairNotReopened, false},
		{"older_helper", `printf 'usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR\n' >&2; exit 2`, ErrPairNotReopened, false},
		{"changed", change + good, ErrPairChanged, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, idle := range []bool{false, true} {
				c := newPairReopenCall(t, tc.script, idle)
				c.turns, c.warm = 3, true
				before := pairFiles(t, c.inputs)
				if err := c.call(); err != tc.want {
					t.Fatalf("idle %v: got %v, want %v", idle, err, tc.want)
				}
				c.checkCalled(t)
				if (len(c.sink.lines) == 1) != tc.published || tc.published && <-c.sink.lines != c.urls("a", "b") {
					t.Fatal("unexpected publication", idle, len(c.sink.lines))
				}
				if tc.want != ErrPairChanged && pairFiles(t, c.inputs) != before {
					t.Fatal("the call changed the saved pair", idle)
				}
			}
		})
	}

	t.Run("changed_while_waiting", func(t *testing.T) {
		c := newPairReopenCall(t, good, false)
		c.turns, c.warm = 3, true
		c.sink.after = func(n int) (int, error) {
			return n, os.WriteFile(filepath.Join(c.prepared.path(0, pairState), "other"), nil, 0600)
		}
		if err := c.call(); err != ErrPairChanged {
			t.Fatal("expected a changed pair", err)
		}
		c.checkCalled(t)
	})
	t.Run("canceled", func(t *testing.T) {
		c := newPairReopenCall(t, `trap 'printf x >>"$seen/ended"; exit 1' INT; `+pairScriptURLs+`
i=0; while [ "$i" -lt 400 ]; do /bin/sleep 0.05; i=$((i+1)); done`, true)
		c.turns, c.warm = 3, true
		before := pairFiles(t, c.inputs)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.ctx = ctx
		c.sink.after = func(n int) (int, error) {
			cancel()
			return n, nil
		}
		if err := c.call(); err != ErrPairNotReopened {
			t.Fatal("expected an unconfirmed session", err)
		}
		if ended, err := os.ReadFile(filepath.Join(c.seen, "ended")); err != nil || string(ended) != "x" {
			t.Fatal("expected one interrupt", len(ended), err)
		}
		c.checkCalled(t)
		if pairFiles(t, c.inputs) != before {
			t.Fatal("a canceled call changed the saved pair")
		}
	})
}

// Every number has a last line of its own, and none of them confirms a serve.
func TestPairWarmResult(t *testing.T) {
	for visits, want := range map[int]string{
		1: "both saved values verified on one visit in a warm session", 2: "both saved values verified on two visits in a warm session",
		3: "both saved values verified on 3 visits in a warm session", 4: "both saved values verified on 4 visits in a warm session",
	} {
		if got := PairWarmed(visits); got != want || got == PairServed(visits) {
			t.Errorf("result of %d visits: %q", visits, got)
		}
	}
	for _, visits := range []int{-1, 0, 5} {
		if err := RunPairWarm(t.Context(), [2]PairInput{}, "", [32]byte{}, "", visits, nil); err != ErrPairNotReopened {
			t.Error("accepted a wrong number", visits, err)
		}
	}
}

// Both processes accept one ASCII digit from 1 to 4 and nothing else.
func TestPairDemandVisits(t *testing.T) {
	for value, want := range map[string]int{"1": 1, "2": 2, "3": 3, "4": 4} {
		if got, err := ParsePairVisits(value); err != nil || got != want {
			t.Error("refused a valid number", value, got, err)
		}
	}
	for _, value := range []string{"", "0", "5", "8", "9", "-1", "+1", "01", "1 ", " 1", "10", "1.0", "a", "\u0661", "\uff11"} {
		if got, err := ParsePairVisits(value); err != errPairVisits || got != 0 {
			t.Errorf("accepted %q: %d %v", value, got, err)
		}
	}
	for visits, want := range map[int]string{
		1: "both saved values verified on one visit", 2: "both saved values verified on two visits",
		3: "both saved values verified on 3 visits", 4: "both saved values verified on 4 visits",
	} {
		if got := PairServed(visits); got != want {
			t.Errorf("result of %d visits: %q", visits, got)
		}
	}
	for _, visits := range []int{-1, 0, 5} {
		if err := RunPairServe(t.Context(), [2]PairInput{}, "", [32]byte{}, "", visits, nil); err != ErrPairNotReopened {
			t.Error("accepted a wrong number", visits, err)
		}
	}
}

// The parent refuses a doubtful source by itself, before the helper starts.
func TestPairReopenCommandRefusals(t *testing.T) {
	journal := func(c *pairCall, name string) string { return filepath.Join(c.prepared.path(0, pairState), name) }
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, c *pairCall)
	}{
		{"unused", func(t *testing.T, c *pairCall) {
			c.inputs = newPairInputs(t)
		}},
		{"swapped", func(_ *testing.T, c *pairCall) { c.inputs[0], c.inputs[1] = c.inputs[1], c.inputs[0] }},
		{"one_claim", func(t *testing.T, c *pairCall) {
			if err := os.Remove(c.prepared.path(1, pairState)); err != nil {
				t.Fatal(err)
			}
		}},
		{"unfinished", func(t *testing.T, c *pairCall) {
			if err := os.Remove(journal(c, "verified.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"pending", func(t *testing.T, c *pairCall) { writePairFile(t, journal(c, "pending"), "") }},
		{"changed_disk", func(t *testing.T, c *pairCall) {
			disk, err := os.OpenFile(journal(c, "volume.img"), os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer disk.Close()
			if _, err := disk.WriteAt([]byte("x"), 1<<20); err != nil {
				t.Fatal(err)
			}
		}},
		{"locked", func(t *testing.T, c *pairCall) {
			store, err := recovery.OpenCommitted(c.prepared.path(0, pairState))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { store.Close() })
		}},
		{"changed_source", func(t *testing.T, c *pairCall) {
			writePairFile(t, filepath.Join(c.inputs[1].Root, "compose.yaml"), "services: {}\n")
		}},
		{"bundle_in_state", func(_ *testing.T, c *pairCall) { c.bundle = c.inputs[1].State }},
		{"canceled", func(t *testing.T, c *pairCall) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			c.ctx = ctx
		}},
		{"failed_stage", func(_ *testing.T, c *pairCall) {
			c.stage = func(string, string, [32]byte) error { return errors.New("stage") }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newPairReopenCall(t, pairScriptURLs+"; "+pairScriptAgain, false)
			tc.setup(t, c)
			before := pairFiles(t, c.inputs)
			if err := c.call(); !errors.Is(err, ErrPairNotReopened) || errors.Is(err, ErrPairLeftover) {
				t.Fatal("expected a refusal before the start", err)
			}
			if files, err := os.ReadDir(c.seen); err != nil || len(files) != 0 || len(c.sink.lines) != 0 {
				t.Fatal("started the helper", len(files), err)
			}
			if pairFiles(t, c.inputs) != before {
				t.Fatal("a refusal changed the files")
			}
			c.checkRemoved(t)
		})
	}
	// The files are too large for pairFiles, so this case looks at the disk alone.
	t.Run("oversized_disk", func(t *testing.T) {
		for _, idle := range []bool{false, true} {
			c := newPairReopenCall(t, pairScriptURLs+"; "+pairScriptAgain, idle)
			// A sparse terabyte takes no space, but nobody can hash it in time.
			disk := journal(c, pairDiskFile)
			if err := os.Truncate(disk, 1<<40); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(disk)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			c.ctx = ctx
			// The parent and the helper both start with this check.
			if _, err := openPairSource(ctx, c.prepared); !errors.Is(err, errPairEvidence) {
				t.Fatal("expected a refused size", idle, err)
			}
			if err := c.call(); err != ErrPairNotReopened {
				t.Fatal("expected a refusal before the start", idle, err)
			}
			if err := ctx.Err(); err != nil {
				t.Fatal("the refusal came only with the deadline", idle, err)
			}
			if files, err := os.ReadDir(c.seen); err != nil || len(files) != 0 || len(c.sink.lines) != 0 || c.staged != "" {
				t.Fatal("staged or started the helper", idle, len(files), err)
			}
			store, err := recovery.OpenCommitted(c.prepared.path(0, pairState))
			if err != nil {
				t.Fatal("the refusal kept the journal lock", idle, err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			after, err := os.Lstat(disk)
			if err != nil || !os.SameFile(before, after) || after.Size() != 1<<40 || !after.ModTime().Equal(before.ModTime()) {
				t.Fatal("the refusal changed the disk", idle, err)
			}
		}
	})
	t.Run("replaced_while_staging", func(t *testing.T) {
		c := newPairReopenCall(t, pairScriptURLs+"; "+pairScriptAgain, false)
		stage := c.stage
		c.stage = func(bundle, dir string, pin [32]byte) error {
			// The same bytes in another file are another snapshot.
			path := journal(c, "claim")
			data, err := os.ReadFile(path)
			if err == nil {
				err = os.WriteFile(path+".new", data, 0600)
			}
			if err == nil {
				err = os.Rename(path+".new", path)
			}
			return errors.Join(err, stage(bundle, dir, pin))
		}
		if err := c.call(); err != ErrPairNotReopened {
			t.Fatal("expected a refusal before the start", err)
		}
		if files, err := os.ReadDir(c.seen); err != nil || len(files) != 0 {
			t.Fatal("started the helper", len(files), err)
		}
		c.checkRemoved(t)
	})
}

// Every refusal comes before the helper starts and changes nothing.
func TestPairCommandRefusals(t *testing.T) {
	link := func(t *testing.T, target string) string {
		t.Helper()
		path := target + "-link"
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(path) })
		return path
	}
	used := func(i int, name string) func(*testing.T, *pairCall) {
		return func(t *testing.T, c *pairCall) {
			if err := os.Mkdir(c.prepared.path(i, name), 0700); err != nil {
				t.Fatal(err)
			}
		}
	}
	afterStage := func(c *pairCall, event func()) {
		stage := c.stage
		c.stage = func(bundle, dir string, pin [32]byte) error {
			err := stage(bundle, dir, pin)
			event()
			return err
		}
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, c *pairCall)
	}{
		{"same_project", func(_ *testing.T, c *pairCall) { c.inputs[1] = c.inputs[0] }},
		{"same_checkout", func(t *testing.T, c *pairCall) {
			c.inputs[1] = PairInput{c.inputs[0].Root, preparePairSample(t, c.inputs[0].Root)}
		}},
		{"same_state", func(_ *testing.T, c *pairCall) { c.inputs[1].State = c.inputs[0].State }},
		{"crossed_states", func(_ *testing.T, c *pairCall) {
			c.inputs[0].State, c.inputs[1].State = c.inputs[1].State, c.inputs[0].State
		}},
		{"same_port", func(t *testing.T, c *pairCall) {
			c.inputs[1].State = pairStateOn(t, c.inputs[1].Root, c.prepared.port(0))
		}},
		{"linked_root", func(t *testing.T, c *pairCall) { c.inputs[1].Root = link(t, c.inputs[1].Root) }},
		{"linked_state", func(t *testing.T, c *pairCall) { c.inputs[1].State = link(t, c.inputs[1].State) }},
		{"unclean_state", func(_ *testing.T, c *pairCall) { c.inputs[1].State += "/." }},
		{"nested_checkout", func(t *testing.T, c *pairCall) {
			root := filepath.Join(c.inputs[0].Root, "nested")
			newPairCheckout(t, root)
			c.inputs[1] = PairInput{root, preparePairSample(t, root)}
		}},
		{"relative_bundle", func(_ *testing.T, c *pairCall) { c.bundle = "bundle" }},
		{"linked_bundle", func(t *testing.T, c *pairCall) { c.bundle = link(t, c.bundle) }},
		{"bundle_in_checkout", func(_ *testing.T, c *pairCall) { c.bundle = filepath.Join(c.inputs[1].Root, ".git") }},
		{"bundle_in_state", func(_ *testing.T, c *pairCall) { c.bundle = c.inputs[1].State }},
		{"checkout_in_bundle", func(_ *testing.T, c *pairCall) { c.bundle = filepath.Dir(c.inputs[0].Root) }},
		{"relative_inputs", func(_ *testing.T, c *pairCall) { c.boot = "boot" }},
		{"inputs_in_checkout", func(_ *testing.T, c *pairCall) { c.boot = filepath.Join(c.inputs[0].Root, ".git") }},
		{"inputs_in_state", func(_ *testing.T, c *pairCall) { c.boot = c.inputs[0].State }},
		{"inputs_as_bundle", func(_ *testing.T, c *pairCall) { c.boot = c.bundle }},
		{"earlier_pair", used(0, "guest-pair")},
		{"earlier_claim", used(1, "guest-pair")},
		{"earlier_probe", used(0, "guest-probe")},
		{"earlier_idle", used(1, "guest-cycle")},
		{"changed_source", func(t *testing.T, c *pairCall) {
			writePairFile(t, filepath.Join(c.inputs[1].Root, "compose.yaml"), "services: {}\n")
		}},
		{"other_branch", func(t *testing.T, c *pairCall) {
			writePairFile(t, filepath.Join(c.inputs[1].Root, ".git", "HEAD"), "ref: refs/heads/topic\n")
		}},
		{"canceled", func(t *testing.T, c *pairCall) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			c.ctx = ctx
		}},
		{"failed_stage", func(_ *testing.T, c *pairCall) {
			c.stage = func(string, string, [32]byte) error { return errors.New("stage") }
		}},
		{"changed_while_staging", func(t *testing.T, c *pairCall) {
			afterStage(c, func() { writePairFile(t, filepath.Join(c.inputs[1].Root, "compose.yaml"), "services: {}\n") })
		}},
		{"used_while_staging", func(t *testing.T, c *pairCall) {
			afterStage(c, func() { used(1, "guest-cycle")(t, c) })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newPairCall(t, pairScriptClaim+"; "+pairScriptURLs+"; "+pairScriptDone)
			tc.setup(t, c)
			err := c.call()
			if !errors.Is(err, ErrPairRefused) || errors.Is(err, ErrPairAttempt) || errors.Is(err, ErrPairLeftover) {
				t.Fatal("expected a refusal before the start", err)
			}
			if files, err := os.ReadDir(c.seen); err != nil || len(files) != 0 || len(c.sink.lines) != 0 {
				t.Fatal("started the helper", len(files), err)
			}
			c.checkRemoved(t)
		})
	}
}

// pairStateOn writes a valid preparation with this port. It tests no port.
func pairStateOn(t *testing.T, root string, port int) string {
	t.Helper()
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		t.Fatal(err)
	}
	model, err := composeplan.IsolateSample(root, project)
	if err != nil {
		t.Fatal(err)
	}
	alloc := state.PortAlloc{Service: "api", Target: 18080, Host: port}
	compose.ApplyPortAllocations(model, map[compose.PortRef]int{{Service: alloc.Service, Target: alloc.Target}: alloc.Host})
	snapshot, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "compose.yaml")
	manifest := state.Manifest{
		Project: project, Root: root, Branch: "main", Hostname: stableHost,
		Files: []string{file}, Inputs: map[string]string{file: checkoutPin},
		ConfigSHA256: digest(snapshot), Ports: []state.PortAlloc{alloc},
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "state")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeSampleState(base, manifest, snapshot, CheckPrepared); err != nil {
		t.Fatal(err)
	}
	return base
}

// A caller that stops waiting ends the helper and gets no confirmation.
func TestPairCommandCancel(t *testing.T) {
	const wait = `trap 'printf x >>"$seen/ended"; exit 1' INT; printf '%s' "$$" >"$seen/pid"
` + pairScriptClaim + `; ` + pairScriptURLs + `
i=0; while [ "$i" -lt 400 ]; do /bin/sleep 0.05; i=$((i+1)); done`
	for _, name := range []string{"canceled", "deadline", "lost_output"} {
		t.Run(name, func(t *testing.T) {
			c := newPairCall(t, wait)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.ctx = ctx
			switch name {
			case "canceled":
				c.sink.after = func(n int) (int, error) {
					cancel()
					return n, nil
				}
			case "deadline":
				c.limit = 2 * time.Second
			case "lost_output":
				c.sink.after = func(int) (int, error) { return 0, errors.New("closed output") }
			}
			if err := c.call(); err != ErrPairAttempt {
				t.Fatal("expected an unconfirmed attempt", err)
			}
			if len(c.sink.lines) != 1 {
				t.Fatal("unexpected publication", len(c.sink.lines))
			}
			if ended, err := os.ReadFile(filepath.Join(c.seen, "ended")); err != nil || string(ended) != "x" {
				t.Fatal("expected one interrupt", len(ended), err)
			}
			data, err := os.ReadFile(filepath.Join(c.seen, "pid"))
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(string(data))
			if err != nil {
				t.Fatal(err)
			}
			if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
				t.Fatal("helper still running", err)
			}
			c.checkCalled(t)
		})
	}
}

// Put a wrong byte at every place of the only valid output and end it there.
// All URLs must come out together, once and only as whole lines.
func TestPairOutput(t *testing.T) {
	a, b := ports.DefaultStart, ports.DefaultStart+1
	checkPairOutput(t, []int{a, b}, PairVerified)
	checkPairOutput(t, []int{a, b, a}, PairIdleVerified)
	checkPairOutput(t, nil, PairSaved)
	checkPairOutput(t, nil, PairReopened)
	checkPairOutput(t, []int{a, b}, PairReopened)
	checkPairOutput(t, []int{a, b}, PairServed(1))
	checkPairOutput(t, []int{a, b}, PairServed(4))
	checkPairOutput(t, []int{a, b}, PairWarmed(1))
	checkPairOutput(t, []int{a, b}, PairWarmed(4))
}

func checkPairOutput(t *testing.T, saved []int, verified string) {
	t.Helper()
	var urls string
	for i, port := range saved {
		urls += fmt.Sprintf("http://127.0.0.1:%d/%s\n", port, strings.Repeat([]string{"0a", "9f", "5c"}[i], 16))
	}
	whole := urls + verified + "\n"
	check := func(name string, published, complete bool, stops int, parts ...string) {
		t.Helper()
		var lines []string
		stopped := 0
		o := newPairOutput(saved, verified, func(line string) error { lines = append(lines, line); return nil }, func() { stopped++ })
		for _, part := range parts {
			if n, err := o.Write([]byte(part)); n != len(part) || err != nil {
				t.Fatal("stopped reading the helper", name, n, err)
			}
		}
		if published != (len(lines) == 1) || published && lines[0] != urls || o.complete() != complete || stopped != stops {
			t.Errorf("%s: %d publications, complete %v, %d stops", name, len(lines), o.complete(), stopped)
		}
		if len(o.data) > len(whole) {
			t.Errorf("%s: stored %d bytes", name, len(o.data))
		}
	}
	// Without a URL nothing may come out at all.
	prints := len(saved) != 0
	check("whole", prints, true, 0, whole)
	check("extra", prints, false, 1, whole, "x", strings.Repeat("x", 1<<16))
	for i := range len(whole) {
		published := prints && i >= len(urls)
		check(fmt.Sprint("split at ", i), prints, true, 0, whole[:i], whole[i:])
		check(fmt.Sprint("ended at ", i), published, false, 0, whole[:i])
		check(fmt.Sprint("wrong at ", i), published, false, 1, whole[:i], "#", whole[i+1:])
	}
}
