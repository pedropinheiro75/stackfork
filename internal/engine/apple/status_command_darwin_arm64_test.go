package apple

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/identity"
)

const (
	commandRecord = "01020f1e2d3c4b5a0001117100000000"

	// Shell steps with the exact lines of the real helper.
	commandStored     = `printf 'status record stored and read back\n'`
	commandRefused    = `printf 'guest status create refused\n' >&2`
	commandFailed     = `printf 'guest status create failed, do not retry this preparation\n' >&2`
	commandVerified   = `printf 'status record verified\n'`
	commandUnverified = `printf 'status record not verified\n' >&2`
	commandURL        = `printf '%s\n' "$url"`
	commandServed     = `printf 'status record verified on two visits\n'`
	commandUnserved   = `printf 'status record not served\n' >&2`
	commandPortBusy   = `printf 'status port is busy\n' >&2`

	commandPath = "0123456789abcdef0123456789abcdef"
)

// commandTrial is one prepared checkout with a shell script in place of
// the helper. The script records its calls in seen and starts no VM.
type commandTrial struct {
	statusCommand
	ctx                        context.Context
	root, base, bundle, inputs string
	project, seen, staged      string

	port int
	sink *commandSink // the public output, only for a serve
}

// commandSink keeps every write. The first line is private in real use, so
// no test prints what it holds.
type commandSink struct {
	lines chan string
	after func(n int) (int, error) // the result of a write, if set
}

func (o *commandSink) Write(p []byte) (int, error) {
	o.lines <- string(p)
	if o.after != nil {
		return o.after(len(p))
	}
	return len(p), nil
}

func newCommandTrial(t *testing.T, op statusOperation, script string) *commandTrial {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &commandTrial{
		ctx: t.Context(), root: filepath.Join(tmp, "checkout"), bundle: filepath.Join(tmp, "bundle"),
		inputs: filepath.Join(tmp, "kernel"), seen: filepath.Join(tmp, "seen"),
	}
	for _, dir := range []string{filepath.Join(s.root, ".git"), s.bundle, s.inputs, s.seen} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	source, err := os.ReadFile("../composeplan/testdata/status/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	s.write(t, filepath.Join(s.root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"))
	s.write(t, filepath.Join(s.root, "compose.yaml"), source)
	s.base = s.prepare(t)
	if s.project, err = identity.ProjectName(s.root, "main"); err != nil {
		t.Fatal(err)
	}
	if s.port, err = CheckPreparedStatus(s.root, s.base); err != nil {
		t.Fatal(err)
	}
	s.statusCommand = statusCommand{op: op, limit: time.Minute, stop: 5 * time.Second, print: time.Minute, stage: func(_, dir string, _ [32]byte) error {
		s.staged = dir
		// Append, so that a second call would show.
		record := fmt.Sprintf("#!/bin/sh\nseen='%s'\nurl='%s'\nprintf '%%s\\n' \"$@\" >>\"$seen/args\"\n/bin/cat >>\"$seen/input\"\n", s.seen, s.url())
		return os.WriteFile(filepath.Join(dir, probeCommand), []byte(record+script+"\n"), 0500)
	}}
	if op.serves() {
		s.sink = &commandSink{lines: make(chan string, 4)}
		s.out = s.sink
	}
	return s
}

func (s *commandTrial) url() string {
	return fmt.Sprintf("http://127.0.0.1:%d/%s", s.port, commandPath)
}

// checkPublished requires one write with exactly the URL line, or none.
func (s *commandTrial) checkPublished(t *testing.T, want bool) {
	t.Helper()
	count := len(s.sink.lines)
	if !want && count != 0 {
		t.Errorf("published %d lines", count)
	}
	if want && (count != 1 || <-s.sink.lines != s.url()+"\n") {
		t.Errorf("want only the URL line, got %d lines", count)
	}
}

func (s *commandTrial) write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func (s *commandTrial) prepare(t *testing.T) string {
	t.Helper()
	base, err := PrepareStatusSample(s.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	return base
}

func (s *commandTrial) call() error {
	return s.run(s.ctx, s.root, s.base, s.bundle, [32]byte{}, s.inputs, commandRecord)
}

// afterStage runs one event between staging and the last checks.
func (s *commandTrial) afterStage(event func()) {
	stage := s.stage
	s.stage = func(bundle, dir string, pin [32]byte) error {
		err := stage(bundle, dir, pin)
		event()
		return err
	}
}

// checkCall requires one helper call with the record only on stdin.
func (s *commandTrial) checkCall(t *testing.T) {
	t.Helper()
	call := []string{s.op.command}
	if s.op.visits != "" {
		call = append(call, "-visits", s.op.visits)
	}
	if s.op.waitPort {
		call = append(call, "-wait-port")
	}
	if s.op.warm {
		call = append(call, "-warm")
	}
	args := strings.Join(append(call, "-boot-inputs", s.inputs, s.root, s.base), "\n") + "\n"
	for name, want := range map[string]string{"args": args, "input": commandRecord} {
		if got, err := os.ReadFile(filepath.Join(s.seen, name)); err != nil || string(got) != want {
			t.Errorf("helper %s: %q %v", name, got, err)
		}
	}
	s.checkRemoved(t)
}

func (s *commandTrial) checkRemoved(t *testing.T) {
	t.Helper()
	if s.staged == "" {
		return
	}
	if _, err := os.Lstat(s.staged); !os.IsNotExist(err) {
		t.Error("kept the private copy", err)
	}
}

// checkExited requires that the helper that wrote ready is gone.
func (s *commandTrial) checkExited(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(s.seen, "ready"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Fatal("helper still running", err)
	}
}

func TestStatusCommandInput(t *testing.T) {
	if entry, err := readStatusEntry(t.Context(), strings.NewReader(commandRecord), time.Minute); err != nil || entry != commandRecord {
		t.Fatal("refused a valid record", err)
	}
	for name, input := range map[string]string{
		"empty":    "",
		"short":    commandRecord[:31],
		"newline":  commandRecord + "\n",
		"repeated": commandRecord + commandRecord,
		"upper":    strings.ToUpper(commandRecord),
		"zeros":    strings.Repeat("0", 32),
		"reserved": commandRecord[:31] + "1",
	} {
		if entry, err := readStatusEntry(t.Context(), strings.NewReader(input), time.Minute); err == nil || entry != "" {
			t.Errorf("accepted %s input", name)
		}
	}
	broken := io.MultiReader(strings.NewReader(commandRecord), iotest.ErrReader(io.ErrUnexpectedEOF))
	if entry, err := readStatusEntry(t.Context(), broken, time.Minute); err == nil || entry != "" {
		t.Error("accepted a record without a clean EOF")
	}
	long := strings.NewReader(strings.Repeat(commandRecord, 100))
	if _, err := readStatusEntry(t.Context(), long, time.Minute); err == nil || long.Len() != 3200-33 {
		t.Errorf("read past the first extra byte, %d left", long.Len())
	}

	// A whole record without EOF must not hold the command.
	for name, want := range map[string]error{"limit": context.DeadlineExceeded, "cancel": context.Canceled} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, w := io.Pipe()
			defer r.Close()
			limit := 50 * time.Millisecond
			if name == "cancel" {
				limit = time.Minute
			}
			go func() {
				io.WriteString(w, commandRecord) // returns once it was read
				if name == "cancel" {
					cancel()
				}
			}()
			if entry, err := readStatusEntry(ctx, r, limit); !errors.Is(err, want) || entry != "" {
				t.Fatal("expected an unfinished input", err)
			}
		})
	}
}

// Every refusal happens before the helper starts, so none of them may
// report an unknown outcome.
func TestStatusCommandRefusals(t *testing.T) {
	errStage := errors.New("stage")
	link := func(t *testing.T, target string) string {
		t.Helper()
		path := target + "-link"
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.Remove(path) })
		return path
	}
	for _, tc := range []struct {
		name  string
		want  error
		setup func(t *testing.T, s *commandTrial)
	}{
		{"linked root", errProbeBundle, func(t *testing.T, s *commandTrial) { s.root = link(t, s.root) }},
		{"linked state", errProbeBundle, func(t *testing.T, s *commandTrial) { s.base = link(t, s.base) }},
		{"linked bundle", errProbeBundle, func(t *testing.T, s *commandTrial) { s.bundle = link(t, s.bundle) }},
		{"relative bundle", errProbeBundle, func(_ *testing.T, s *commandTrial) { s.bundle = "bundle" }},
		{"checkout as bundle", errProbeBundle, func(_ *testing.T, s *commandTrial) { s.bundle = filepath.Join(s.root, ".git") }},
		{"state as bundle", errProbeBundle, func(_ *testing.T, s *commandTrial) { s.bundle = s.base }},
		{"relative inputs", errProbeBundle, func(_ *testing.T, s *commandTrial) { s.inputs = "kernel" }},
		{"unclean inputs", errProbeBundle, func(_ *testing.T, s *commandTrial) { s.inputs += "/." }},
		{"changed source", errProbeBundle, func(t *testing.T, s *commandTrial) {
			s.write(t, filepath.Join(s.root, "compose.yaml"), []byte("services: {}\n"))
		}},
		{"canceled", context.Canceled, func(t *testing.T, s *commandTrial) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			s.ctx = ctx
		}},
		{"failed stage", errStage, func(_ *testing.T, s *commandTrial) {
			stage := s.stage
			s.stage = func(bundle, dir string, pin [32]byte) error {
				return errors.Join(stage(bundle, dir, pin), errStage)
			}
		}},
		{"unusable helper", os.ErrPermission, func(t *testing.T, s *commandTrial) {
			s.afterStage(func() {
				if err := os.Chmod(filepath.Join(s.staged, probeCommand), 0400); err != nil {
					t.Fatal(err)
				}
			})
		}},
		{"canceled while staging", context.Canceled, func(t *testing.T, s *commandTrial) {
			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)
			s.ctx = ctx
			s.afterStage(cancel)
		}},
		{"source changed while staging", composeplan.ErrIdentity, func(t *testing.T, s *commandTrial) {
			s.afterStage(func() { s.write(t, filepath.Join(s.root, "compose.yaml"), []byte("services: {}\n")) })
		}},
		{"preparation replaced while staging", composeplan.ErrIdentity, func(t *testing.T, s *commandTrial) {
			s.afterStage(func() {
				port, err := CheckPreparedStatus(s.root, s.base)
				if err != nil {
					t.Fatal(err)
				}
				// Only a busy port gives the next preparation another one.
				held, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
				if err != nil {
					t.Fatal(err)
				}
				defer held.Close()
				other := s.prepare(t)
				for _, name := range []string{"manifest.json", "compose.json"} {
					data, err := os.ReadFile(filepath.Join(other, s.project, name))
					if err != nil {
						t.Fatal(err)
					}
					s.write(t, filepath.Join(s.base, s.project, name), data)
				}
				if next, err := CheckPreparedStatus(s.root, s.base); err != nil || next == port {
					t.Fatal("the swap needs another valid preparation", next, err)
				}
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newCommandTrial(t, statusCreate, commandStored)
			tc.setup(t, s)
			err := s.call()
			if !errors.Is(err, tc.want) || errors.Is(err, ErrStatusUnknown) || errors.Is(err, ErrStatusCleanup) {
				t.Fatal("expected a refusal before the start", err)
			}
			if files, err := os.ReadDir(s.seen); err != nil || len(files) != 0 {
				t.Fatal("started the helper", files, err)
			}
			s.checkRemoved(t)
		})
	}
}

// checkTranscript runs one script and requires its exact outcome.
func checkTranscript(t *testing.T, op statusOperation, script string, want error) {
	t.Helper()
	s := newCommandTrial(t, op, script)
	if err := s.call(); err != want {
		t.Errorf("got %v, want %v", err, want)
	}
	s.checkCall(t)
}

func TestStatusCommandTranscript(t *testing.T) {
	const flood = "/usr/bin/head -c 4194304 /dev/zero"
	for _, tc := range []struct {
		name, script string
		want         error
	}{
		{"stored", commandStored, nil},
		{"refused", commandRefused + "; exit 1", errStatusRefused},
		{"attempt", commandFailed + "; exit 1", ErrStatusUnknown},
		{"silent", "exit 0", ErrStatusUnknown},
		{"silent failure", "exit 1", ErrStatusUnknown},
		{"stored with failure", commandStored + "; exit 1", ErrStatusUnknown},
		{"stored then killed", commandStored + "; kill -KILL $$", ErrStatusUnknown},
		{"no newline", "printf 'status record stored and read back'", ErrStatusUnknown},
		{"repeated", commandStored + "; " + commandStored, ErrStatusUnknown},
		{"extra byte", commandStored + "; printf x", ErrStatusUnknown},
		{"diagnostic", commandStored + "; printf x >&2", ErrStatusUnknown},
		{"wrong stream", commandStored + " >&2", ErrStatusUnknown},
		{"long output", commandStored + "; " + flood, ErrStatusUnknown},
		{"long diagnostics", flood + " >&2; " + commandStored, ErrStatusUnknown},
		{"refused with success", commandRefused, ErrStatusUnknown},
		{"refused as usage", commandRefused + "; exit 2", ErrStatusUnknown},
		{"refused with output", "printf x; " + commandRefused + "; exit 1", ErrStatusUnknown},
		{"refused twice", commandRefused + "; " + commandRefused + "; exit 1", ErrStatusUnknown},
		{"read answer", commandVerified, ErrStatusUnknown},
		{"read refusal", commandUnverified + "; exit 1", ErrStatusUnknown},
		{"busy port", commandPortBusy + "; exit 1", ErrStatusUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) { checkTranscript(t, statusCreate, tc.script, tc.want) })
	}

	// Keep draining after the bound, so the helper never sees a closed pipe.
	var out statusOutput
	for range 3 {
		if n, err := out.Write(make([]byte, 100)); n != 100 || err != nil {
			t.Fatal("stopped reading the helper", n, err)
		}
	}
	if len(out.data) != statusOutputLimit {
		t.Fatal("unexpected bound", len(out.data))
	}
}

// Only the two lines of a read count for a read. The answers of a create or
// of a helper without this command never do.
func TestStatusCommandReadTranscript(t *testing.T) {
	for _, tc := range []struct {
		name, script string
		want         error
	}{
		{"verified", commandVerified, nil},
		{"not verified", commandUnverified + "; exit 1", errStatusRefused},
		{"older helper", `printf 'usage: stackfork-guest check-status-inputs [-boot-inputs DIR]\n' >&2; exit 2`, ErrStatusUnknown},
		{"silent", "exit 0", ErrStatusUnknown},
		{"silent failure", "exit 1", ErrStatusUnknown},
		{"verified with failure", commandVerified + "; exit 1", ErrStatusUnknown},
		{"verified as usage", commandVerified + "; exit 2", ErrStatusUnknown},
		{"verified then killed", commandVerified + "; kill -KILL $$", ErrStatusUnknown},
		{"no newline", "printf 'status record verified'", ErrStatusUnknown},
		{"repeated", commandVerified + "; " + commandVerified, ErrStatusUnknown},
		{"record in output", commandVerified + `; /bin/cat "$seen/input"`, ErrStatusUnknown},
		{"diagnostic", commandVerified + "; printf x >&2", ErrStatusUnknown},
		{"wrong stream", commandVerified + " >&2", ErrStatusUnknown},
		{"both answers", commandVerified + "; " + commandUnverified, ErrStatusUnknown},
		{"not verified with success", commandUnverified, ErrStatusUnknown},
		{"create answer", commandStored, ErrStatusUnknown},
		{"create refusal", commandRefused + "; exit 1", ErrStatusUnknown},
		{"create failure", commandFailed + "; exit 1", ErrStatusUnknown},
		{"busy port", commandPortBusy + "; exit 1", ErrStatusUnknown},
		{"create and read answers", commandStored + "; " + commandVerified, ErrStatusUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) { checkTranscript(t, statusRead, tc.script, tc.want) })
	}
}

// Split the only valid output at every byte, end it there and put a wrong
// byte there. The URL must come out once, and only as a whole line.
func TestStatusCommandServeBytes(t *testing.T) {
	for _, visits := range []int{1, 2, 3, 8} {
		t.Run(strconv.Itoa(visits), func(t *testing.T) { checkServeBytes(t, serveOn(t, visits).done) })
	}
}

func checkServeBytes(t *testing.T, done string) {
	t.Helper()
	const origin = "http://127.0.0.1:20000/"
	url := origin + commandPath + "\n"
	whole := url + done
	check := func(name string, published, complete bool, stops int, parts ...string) {
		t.Helper()
		var lines []string
		stopped := 0
		o := &statusServeOutput{
			statusOutput: new(statusOutput), origin: origin, done: done,
			publish: func(line string) error { lines = append(lines, line); return nil },
			stop:    func() { stopped++ },
		}
		for _, part := range parts {
			if n, err := o.Write([]byte(part)); n != len(part) || err != nil {
				t.Fatalf("%s: stopped reading the helper: %d %v", name, n, err)
			}
		}
		var want []string
		if published {
			want = []string{url}
		}
		if !slices.Equal(lines, want) || o.complete() != complete || stopped != stops {
			t.Errorf("%s: %d lines, complete %v, %d stops", name, len(lines), o.complete(), stopped)
		}
	}
	for i := range len(whole) + 1 {
		at := strconv.Itoa(i)
		check("split at "+at, true, true, 0, whole[:i], whole[i:])
		check("end at "+at, i >= len(url), i == len(whole), 0, whole[:i])
		check("wrong byte at "+at, i >= len(url), false, 1, whole[:i], "\x00"+whole[i:])
	}
	check("single bytes", true, true, 0, strings.Split(whole, "")...)
	check("flood", true, false, 1, whole, strings.Repeat(whole, 1000))
}

// serveOn returns the operation for a valid number of visits.
func serveOn(t *testing.T, visits int) statusOperation {
	t.Helper()
	op, err := serveStatusOn(visits, false, false)
	if err != nil {
		t.Fatal(err)
	}
	return op
}

func TestStatusCommandVisitCount(t *testing.T) {
	lines := map[int]string{
		1: "one visit", 2: "two visits", 3: "3 visits", 4: "4 visits",
		5: "5 visits", 6: "6 visits", 7: "7 visits", 8: "8 visits",
	}
	for visits, words := range lines {
		value := strconv.Itoa(visits)
		if got, err := ParseStatusVisits(value); err != nil || got != visits {
			t.Errorf("refused %s: %d %v", value, got, err)
		}
		op := serveOn(t, visits)
		if want := "status record verified on " + words + "\n"; op.done != want {
			t.Errorf("result for %s: %q, want %q", value, op.done, want)
		}
		if visits == 2 {
			value = "" // the call that every helper accepts
		}
		if op.visits != value || op.command != statusServe.command || op.refused != statusServe.refused {
			t.Errorf("wrong call for %d visits: %+v", visits, op)
		}
	}
	if serveOn(t, 2) != statusServe {
		t.Error("two visits changed the default call")
	}
	for _, value := range []string{
		"", "0", "9", "10", "03", "-1", "+3", " 3", "3 ", "3\n", "3.0", "0x3", "x", "/", ":", "\x00", "\xb3", "³", "٣", "３", "two",
	} {
		if got, err := ParseStatusVisits(value); err != errStatusVisits || got != 0 {
			t.Errorf("accepted %q: %d %v", value, got, err)
		}
	}
	// A wrong number must not even read the record.
	for _, visits := range []int{-1, 0, 9, 256 + 3} {
		in := strings.NewReader(commandRecord)
		out := &commandSink{lines: make(chan string, 4)}
		if err := RunStatusServe(t.Context(), "", "", "", [32]byte{}, "", visits, visits == 0, visits == 9, in, out); err != errStatusVisits {
			t.Errorf("%d visits: %v", visits, err)
		}
		if in.Len() != len(commandRecord) || len(out.lines) != 0 {
			t.Errorf("%d visits: read or wrote something", visits)
		}
	}
}

// The helper must confirm exactly the number that it was asked for.
func TestStatusCommandServeVisits(t *testing.T) {
	counts := []int{1, 2, 3, 8}
	result := func(visits int) string {
		return "printf 'status record verified on " + StatusVisits(visits) + "\\n'"
	}
	for _, asked := range counts {
		check := func(name, script string, want error, published bool) {
			t.Run(fmt.Sprintf("%d/%s", asked, name), func(t *testing.T) {
				s := newCommandTrial(t, serveOn(t, asked), script)
				if err := s.call(); err != want {
					t.Errorf("got %v, want %v", err, want)
				}
				s.checkCall(t)
				s.checkPublished(t, published)
			})
		}
		for _, confirmed := range counts {
			want := ErrStatusUnknown
			if confirmed == asked {
				want = nil
			}
			check(fmt.Sprintf("confirmed %d", confirmed), commandURL+"; "+result(confirmed), want, true)
		}
		check("busy port", commandPortBusy+"; exit 1", ErrStatusPortBusy, false)
		check("not served", commandUnserved+"; exit 1", errStatusRefused, false)
		check("failed exit", commandURL+"; "+result(asked)+"; exit 1", ErrStatusUnknown, true)
	}
	for name, line := range map[string]string{
		"digit for one": "1 visit", "plural for one": "1 visits", "word for three": "three visits",
		"padded": "03 visits", "other digit": "30 visits", "no number": "visits",
	} {
		t.Run(name, func(t *testing.T) {
			asked := 3
			if strings.HasSuffix(name, "one") {
				asked = 1
			}
			s := newCommandTrial(t, serveOn(t, asked), commandURL+"; printf 'status record verified on "+line+"\\n'")
			if err := s.call(); err != ErrStatusUnknown {
				t.Errorf("got %v, want %v", err, ErrStatusUnknown)
			}
			s.checkCall(t)
			s.checkPublished(t, true)
		})
	}

	// A helper from before the flag prints its usage and stops.
	t.Run("older helper", func(t *testing.T) {
		s := newCommandTrial(t, serveOn(t, 3), `[ "$2" != -visits ] || { printf 'usage: stackfork-guest serve-status-owned -boot-inputs DIR ROOT STATE_DIR\n' >&2; exit 2; }
`+commandURL+"; "+result(3))
		if err := s.call(); err != ErrStatusUnknown {
			t.Errorf("got %v, want %v", err, ErrStatusUnknown)
		}
		s.checkCall(t)
		s.checkPublished(t, false)
	})
}

// A wait changes only the call. The helper answers it like any other serve,
// and one from before the flag must not serve without the wait.
func TestStatusCommandServeWait(t *testing.T) {
	const older = `for arg; do
	[ "$arg" != -wait-port ] || { printf 'usage: stackfork-guest serve-status-owned [-visits N] -boot-inputs DIR ROOT STATE_DIR\n' >&2; exit 2; }
done
`
	for _, visits := range []int{2, 3} {
		plain := serveOn(t, visits)
		waiting, err := serveStatusOn(visits, true, false)
		if err != nil {
			t.Fatal(err)
		}
		if !waiting.waitPort || plain.waitPort {
			t.Fatal("wrong operation for a wait", waiting.waitPort, plain.waitPort)
		}
		served := commandURL + "; printf 'status record verified on " + StatusVisits(visits) + "\\n'"
		for _, tc := range []struct {
			name, script string
			op           statusOperation
			want         error
			published    bool
		}{
			{"served", served, waiting, nil, true},
			{"busy port", commandPortBusy + "; exit 1", waiting, ErrStatusPortBusy, false},
			{"not served", commandUnserved + "; exit 1", waiting, errStatusRefused, false},
			{"busy port after the URL", commandURL + "; " + commandPortBusy + "; exit 1", waiting, ErrStatusUnknown, true},
			{"older helper", older + served, waiting, ErrStatusUnknown, false},
			{"older helper without a wait", older + served, plain, nil, true},
		} {
			t.Run(fmt.Sprintf("%d/%s", visits, tc.name), func(t *testing.T) {
				s := newCommandTrial(t, tc.op, tc.script)
				if err := s.call(); err != tc.want {
					t.Errorf("got %v, want %v", err, tc.want)
				}
				s.checkCall(t)
				s.checkPublished(t, tc.published)
			})
		}
	}
}

// A warm session has the same result line, so only the flag tells the helper.
// One from before the flag must not serve with a boot for each visit instead.
func TestStatusCommandServeWarm(t *testing.T) {
	const older = `for arg; do
	[ "$arg" != -warm ] || { printf 'usage: stackfork-guest serve-status-owned [-visits N] [-wait-port] -boot-inputs DIR ROOT STATE_DIR\n' >&2; exit 2; }
done
`
	for _, visits := range []int{2, 3} {
		for _, waitPort := range []bool{false, true} {
			plain, err := serveStatusOn(visits, waitPort, false)
			if err != nil {
				t.Fatal(err)
			}
			warm, err := serveStatusOn(visits, waitPort, true)
			if err != nil {
				t.Fatal(err)
			}
			want := plain
			want.warm = true
			if plain.warm || warm != want {
				t.Fatal("the option must change only its own flag", plain.warm, warm.warm)
			}
			served := commandURL + "; printf 'status record verified on " + StatusVisits(visits) + "\\n'"
			for _, tc := range []struct {
				name, script string
				op           statusOperation
				want         error
				published    bool
			}{
				{"served", served, warm, nil, true},
				{"failed end after the visits", commandURL + "; " + commandUnserved + "; exit 1", warm, ErrStatusUnknown, true},
				{"busy port", commandPortBusy + "; exit 1", warm, ErrStatusPortBusy, false},
				{"older helper", older + served, warm, ErrStatusUnknown, false},
				{"older helper without the option", older + served, plain, nil, true},
			} {
				t.Run(fmt.Sprintf("%d/%t/%s", visits, waitPort, tc.name), func(t *testing.T) {
					s := newCommandTrial(t, tc.op, tc.script)
					if err := s.call(); err != tc.want {
						t.Errorf("got %v, want %v", err, tc.want)
					}
					s.checkCall(t)
					s.checkPublished(t, tc.published)
				})
			}
		}
	}
}

func TestStatusCommandServeTranscript(t *testing.T) {
	const flood = "/usr/bin/head -c 4194304 /dev/zero"
	check := func(name, script string, want error, published bool) {
		t.Run(name, func(t *testing.T) {
			s := newCommandTrial(t, statusServe, script)
			if err := s.call(); err != want {
				t.Errorf("got %v, want %v", err, want)
			}
			s.checkCall(t)
			s.checkPublished(t, published)
		})
	}
	for _, tc := range []struct {
		name, script string
		want         error
		published    bool
	}{
		{"served", commandURL + "; " + commandServed, nil, true},
		{"not served", commandUnserved + "; exit 1", errStatusRefused, false},
		{"not served after the URL", commandURL + "; " + commandUnserved + "; exit 1", ErrStatusUnknown, true},
		{"busy port", commandPortBusy + "; exit 1", ErrStatusPortBusy, false},
		{"busy port after the URL", commandURL + "; " + commandPortBusy + "; exit 1", ErrStatusUnknown, true},
		{"busy port with output", "printf x; " + commandPortBusy + "; exit 1", ErrStatusUnknown, false},
		{"busy port with success", commandPortBusy, ErrStatusUnknown, false},
		{"busy port as usage", commandPortBusy + "; exit 2", ErrStatusUnknown, false},
		{"busy port then killed", commandPortBusy + "; kill -KILL $$", ErrStatusUnknown, false},
		{"busy port twice", commandPortBusy + "; " + commandPortBusy + "; exit 1", ErrStatusUnknown, false},
		{"busy port without newline", "printf 'status port is busy' >&2; exit 1", ErrStatusUnknown, false},
		{"busy port on stdout", "printf 'status port is busy\n'; exit 1", ErrStatusUnknown, false},
		{"both refusals", commandPortBusy + "; " + commandUnserved + "; exit 1", ErrStatusUnknown, false},
		{"older helper", `printf 'usage: stackfork-guest check-status-inputs [-boot-inputs DIR]\n' >&2; exit 2`, ErrStatusUnknown, false},
		{"silent", "exit 0", ErrStatusUnknown, false},
		{"silent failure", "exit 1", ErrStatusUnknown, false},
		{"only the URL", commandURL, ErrStatusUnknown, true},
		{"only the result", commandServed, ErrStatusUnknown, false},
		{"result first", commandServed + "; " + commandURL, ErrStatusUnknown, false},
		{"one line", `printf '%s' "$url"; ` + commandServed, ErrStatusUnknown, false},
		{"unfinished URL", `printf '%s' "$url"`, ErrStatusUnknown, false},
		{"unfinished result", commandURL + "; printf 'status record verified on two visits'", ErrStatusUnknown, true},
		{"repeated URL", commandURL + "; " + commandURL + "; " + commandServed, ErrStatusUnknown, true},
		{"repeated result", commandURL + "; " + commandServed + "; " + commandServed, ErrStatusUnknown, true},
		{"extra byte", commandURL + "; " + commandServed + "; printf x", ErrStatusUnknown, true},
		{"diagnostic", commandURL + "; " + commandServed + "; printf x >&2", ErrStatusUnknown, true},
		{"wrong stream", commandURL + " >&2; " + commandServed, ErrStatusUnknown, false},
		{"read answer", commandURL + "; " + commandVerified, ErrStatusUnknown, true},
		{"served with failure", commandURL + "; " + commandServed + "; exit 1", ErrStatusUnknown, true},
		{"served then killed", commandURL + "; " + commandServed + "; kill -KILL $$", ErrStatusUnknown, true},
		{"flood", flood + "; " + commandURL + "; " + commandServed, ErrStatusUnknown, false},
		{"flood after the URL", commandURL + "; " + flood + "; " + commandServed, ErrStatusUnknown, true},
		{"long diagnostics", flood + " >&2; " + commandURL + "; " + commandServed, ErrStatusUnknown, true},
	} {
		check(tc.name, tc.script, tc.want, tc.published)
	}

	// Only the exact address of this preparation counts, whatever follows.
	for name, line := range map[string]string{
		"other port":    `http://127.0.0.1:$((port + 1))/$path`,
		"no port":       `http://127.0.0.1/$path`,
		"padded port":   `http://127.0.0.1:0$port/$path`,
		"localhost":     `http://localhost:$port/$path`,
		"other host":    `http://127.0.0.2:$port/$path`,
		"user":          `http://user@127.0.0.1:$port/$path`,
		"HTTPS":         `https://127.0.0.1:$port/$path`,
		"upper scheme":  `HTTP://127.0.0.1:$port/$path`,
		"leading space": ` $url`,
		"no path":       `http://127.0.0.1:$port/`,
		"short path":    `${url%?}`,
		"long path":     `${url}0`,
		"upper path":    `http://127.0.0.1:$port/0123456789ABCDEF0123456789abcdef`,
		"other path":    `${url%?}g`,
		"nested path":   `$url/`,
		"query":         `$url?`,
		"escape":        `${url%???}%30`,
		"CRLF":          `$url` + "\r",
	} {
		script := `port=${url##*:}; port=${port%%/*}; path=${url##*/}; printf '%s\n' "` + line + `"; ` + commandServed
		check(name, script, ErrStatusUnknown, false)
	}
}

// The helper finishes only after its first line has left the command.
func TestStatusCommandServeLive(t *testing.T) {
	s := newCommandTrial(t, statusServe, commandURL+`
i=0
while [ ! -e "$seen/visited" ]; do
	i=$((i + 1))
	[ $i -lt 1000 ] || exit 1
	/bin/sleep 0.01
done
`+commandServed)
	s.sink.after = func(n int) (int, error) {
		return n, os.WriteFile(filepath.Join(s.seen, "visited"), nil, 0600)
	}
	if err := s.call(); err != nil {
		t.Fatal("the URL did not leave before the helper finished", err)
	}
	s.checkCall(t)
	s.checkPublished(t, true)
}

// Each helper here would wait forever. The command must interrupt it, wait
// for it and only then remove its copy. An after function replaces the
// result of the public write. It can cancel the call or block on release.
func TestStatusCommandServeStopped(t *testing.T) {
	for _, tc := range []struct {
		name, output string
		published    bool
		after        func(n int, cancel func(), release <-chan struct{}) (int, error)
	}{
		{"wrong URL", `printf 'http://localhost/\n'`, false, nil},
		{"text after the URL", commandURL + "; printf x", true, nil},
		{"failed write", commandURL, true, func(int, func(), <-chan struct{}) (int, error) {
			return 0, io.ErrClosedPipe
		}},
		{"short write", commandURL, true, func(n int, _ func(), _ <-chan struct{}) (int, error) {
			return n - 1, nil
		}},
		{"blocked write", commandURL, true, func(n int, _ func(), release <-chan struct{}) (int, error) {
			<-release
			return n, nil
		}},
		{"canceled write", commandURL, true, func(n int, cancel func(), release <-chan struct{}) (int, error) {
			cancel()
			<-release
			return n, nil
		}},
		{"canceled visit", commandURL, true, func(n int, cancel func(), _ <-chan struct{}) (int, error) {
			cancel()
			return n, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newCommandTrial(t, statusServe, "finish() {\n"+commandUnserved+
				"\n[ -x \"$0\" ] && : >\"$seen/stopped\"\nexit 1\n}\ntrap finish INT\necho $$ >\"$seen/ready\"\n"+
				tc.output+"\nwhile :; do /bin/sleep 0.05; done")
			// See TestStatusCommandInterrupted for the signal.
			ctx, cancel := signal.NotifyContext(t.Context(), os.Interrupt)
			defer cancel()
			s.ctx = ctx
			release := make(chan struct{})
			defer close(release)
			if tc.after != nil {
				s.sink.after = func(n int) (int, error) { return tc.after(n, cancel, release) }
			}
			if tc.name == "blocked write" {
				s.print = 200 * time.Millisecond
			}
			start := time.Now()
			if err := s.call(); err != ErrStatusUnknown {
				t.Errorf("got %v, want %v", err, ErrStatusUnknown)
			}
			if elapsed := time.Since(start); elapsed > 30*time.Second {
				t.Error("the helper outlived its session", elapsed)
			}
			s.checkCall(t)
			s.checkPublished(t, tc.published)
			s.checkExited(t)
			if _, err := os.Lstat(filepath.Join(s.seen, "stopped")); err != nil {
				t.Error("wrong order of stop and cleanup", err)
			}
		})
	}
}

// Only a serve gets the lifetime pipe. It must stay open and empty while the
// helper runs, and close when the command returns.
func TestStatusCommandOwner(t *testing.T) {
	const absent = "[ ! -p /dev/fd/3 ] || exit 1; "
	checkTranscript(t, statusCreate, absent+commandStored, nil)
	checkTranscript(t, statusRead, absent+commandVerified, nil)

	// The reader outlives the helper, so it must not keep its output open.
	s := newCommandTrial(t, statusServe, `[ -p /dev/fd/3 ] || exit 1
{ /bin/cat <&3 >"$seen/owner"; : >"$seen/lost"; } >/dev/null 2>&1 &
/bin/sleep 0.3
[ ! -e "$seen/lost" ] || exit 1
`+commandURL+"; "+commandServed)
	if err := s.call(); err != nil {
		t.Fatal("the pipe did not stay open for the helper", err)
	}
	s.checkCall(t)
	s.checkPublished(t, true)
	lost := filepath.Join(s.seen, "lost")
	for start := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Lstat(lost); err == nil {
			break
		}
		if time.Since(start) > 10*time.Second {
			t.Fatal("the pipe stayed open after the command")
		}
	}
	if data, err := os.ReadFile(filepath.Join(s.seen, "owner")); err != nil || len(data) != 0 {
		t.Fatal("the pipe carried data", len(data), err)
	}

	// A helper that cannot start leaves nothing behind.
	s = newCommandTrial(t, statusServe, commandServed)
	s.afterStage(func() {
		if err := os.Chmod(filepath.Join(s.staged, probeCommand), 0400); err != nil {
			t.Fatal(err)
		}
	})
	if err := s.call(); !errors.Is(err, os.ErrPermission) || errors.Is(err, ErrStatusUnknown) {
		t.Fatal("expected a failed start", err)
	}
	s.checkRemoved(t)
	s.checkPublished(t, false)
}

func TestStatusCommandInterrupted(t *testing.T) {
	// The private copy must still exist while the helper stops.
	const stopped = `; [ -x "$0" ] && : >"$seen/stopped"; `
	for _, tc := range []struct {
		name string
		op   statusOperation
		trap string
		want error
	}{
		{"attempt", statusCreate, commandFailed + stopped + "exit 1", ErrStatusUnknown},
		{"refused", statusCreate, commandRefused + stopped + "exit 1", errStatusRefused},
		{"late success", statusCreate, commandStored + stopped + "exit 0", ErrStatusUnknown},
		{"ignored", statusCreate, "", ErrStatusUnknown},
		{"deadline", statusCreate, commandFailed + stopped + "exit 1", ErrStatusUnknown},
		{"read", statusRead, commandUnverified + stopped + "exit 1", errStatusRefused},
		{"late read", statusRead, commandVerified + stopped + "exit 0", ErrStatusUnknown},
		{"serve", statusServe, commandUnserved + stopped + "exit 1", errStatusRefused},
		{"busy port", statusServe, commandPortBusy + stopped + "exit 1", ErrStatusUnknown},
		{"late serve", statusServe, commandURL + "; " + commandServed + stopped + "exit 0", ErrStatusUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The trap contains single quotes, so keep it in a function.
			trap := "trap '' INT"
			if tc.trap != "" {
				trap = "finish() {\n" + tc.trap + "\n}\ntrap finish INT"
			}
			s := newCommandTrial(t, tc.op, trap+"\necho $$ >\"$seen/ready\"\nwhile :; do /bin/sleep 0.05; done")
			// A shell cannot trap a signal that it inherited as ignored, for
			// example from a background job. Catching it here resets it.
			ctx, cancel := signal.NotifyContext(t.Context(), os.Interrupt)
			defer cancel()
			s.ctx = ctx
			ready := filepath.Join(s.seen, "ready")
			switch tc.name {
			case "ignored":
				s.stop = 200 * time.Millisecond
			case "deadline":
				s.limit = time.Second
			}
			if tc.name != "deadline" {
				go func() {
					for ctx.Err() == nil {
						if _, err := os.Lstat(ready); err == nil {
							cancel()
							return
						}
						time.Sleep(5 * time.Millisecond)
					}
				}()
			}
			start := time.Now()
			if err := s.call(); err != tc.want {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if elapsed := time.Since(start); elapsed > 30*time.Second {
				t.Fatal("the helper outlived its limit", elapsed)
			}
			s.checkRemoved(t)
			if tc.name == "deadline" {
				return // a slow start can end before the trap is set
			}
			s.checkCall(t)
			s.checkExited(t)
			if s.sink != nil {
				s.checkPublished(t, false)
			}
			if _, err := os.Lstat(filepath.Join(s.seen, "stopped")); (err == nil) != (tc.trap != "") {
				t.Fatal("wrong order of stop and cleanup", err)
			}
		})
	}
}

// A copy that cannot be removed must not hide what happened to the record.
func TestStatusCommandCleanup(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	for _, tc := range []struct {
		op     statusOperation
		script string
		want   error
	}{
		{statusCreate, commandStored, ErrStatusCleanup},
		{statusCreate, commandRefused + "; exit 1", errStatusRefused},
		{statusCreate, commandFailed + "; exit 1", ErrStatusUnknown},
		{statusRead, commandVerified, ErrStatusCleanup},
		{statusRead, commandUnverified + "; exit 1", errStatusRefused},
		{statusRead, "exit 1", ErrStatusUnknown},
		{statusServe, commandURL + "; " + commandServed, ErrStatusCleanup},
		{statusServe, commandUnserved + "; exit 1", errStatusRefused},
		{statusServe, commandPortBusy + "; exit 1", ErrStatusPortBusy},
		{statusServe, commandURL + "; exit 1", ErrStatusUnknown},
		{serveOn(t, 1), commandURL + "; printf 'status record verified on one visit\\n'", ErrStatusCleanup},
		{serveOn(t, 3), commandPortBusy + "; exit 1", ErrStatusPortBusy},
		{serveOn(t, 3), commandURL + "; " + commandServed, ErrStatusUnknown},
	} {
		s := newCommandTrial(t, tc.op, "/bin/chmod 0500 .\n"+tc.script)
		err := s.call()
		if chmod := os.Chmod(s.staged, 0700); chmod != nil {
			t.Fatal(chmod)
		}
		if remove := os.RemoveAll(s.staged); remove != nil {
			t.Fatal(remove)
		}
		for _, outcome := range []error{ErrStatusCleanup, errStatusRefused, ErrStatusPortBusy, ErrStatusUnknown} {
			if errors.Is(err, outcome) != (outcome == tc.want) {
				t.Errorf("%s: got %v, want %v", tc.op.command, err, tc.want)
			}
		}
		// Only a failed serve reports the copy beside its own outcome.
		if want := tc.op.serves() && tc.want != ErrStatusCleanup; errors.Is(err, ErrStatusLeftover) != want {
			t.Errorf("%s: got %v, want a leftover copy %v", tc.op.command, err, want)
		}
	}
}

// No refused bundle may leave an executable helper. The accepted bundle
// needs a real Go build, which the CLI tests provide.
func TestStatusCommandStaging(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(tmp, "bundle")
	if err := os.Mkdir(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	put := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bundle, name), data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	refuse := func(name string, pin [32]byte, want ...string) {
		t.Helper()
		dir, err := os.MkdirTemp(tmp, "stage")
		if err != nil {
			t.Fatal(err)
		}
		if err := stageStatus(bundle, dir, pin); err == nil {
			t.Errorf("%s: accepted the bundle", name)
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, file := range files {
			got = append(got, file.Name())
			if info, err := file.Info(); err != nil || info.Mode()&0111 != 0 {
				t.Errorf("%s: %s is executable: %v", name, file.Name(), err)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: copied %v, want %v", name, got, want)
		}
	}
	data := []byte("not a trial binary")
	pin := sha256.Sum256(data)
	for _, name := range []string{probeCommand, "init", "launcher", "api"} {
		put(name, data)
	}
	refuse("API bundle", pin, "init", "launcher", probeCommand)
	put("status", data)
	refuse("no build information", pin, "init", "launcher", probeCommand, "status")
	refuse("wrong digest", sha256.Sum256(nil), probeCommand)

	// This test binary is a Go build of another program.
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	program, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	put(probeCommand, program)
	refuse("another program", sha256.Sum256(program), "init", "launcher", probeCommand, "status")

	if err := os.Chmod(bundle, 0755); err != nil {
		t.Fatal(err)
	}
	refuse("shared bundle", sha256.Sum256(program))
}
