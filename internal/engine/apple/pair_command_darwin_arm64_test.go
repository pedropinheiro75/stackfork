package apple

import (
	"context"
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
	want := strings.Join([]string{verb, "-boot-inputs", c.boot,
		c.inputs[0].Root, c.inputs[0].State, c.inputs[1].Root, c.inputs[1].State}, "\n") + "\n"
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
	check("whole", true, true, 0, whole)
	check("extra", true, false, 1, whole, "x", strings.Repeat("x", 1<<16))
	for i := range len(whole) {
		published := i >= len(urls)
		check(fmt.Sprint("split at ", i), true, true, 0, whole[:i], whole[i:])
		check(fmt.Sprint("ended at ", i), published, false, 0, whole[:i])
		check(fmt.Sprint("wrong at ", i), published, false, 1, whole[:i], "#", whole[i+1:])
	}
}
