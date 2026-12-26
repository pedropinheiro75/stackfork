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
)

// commandTrial is one prepared checkout with a shell script in place of
// the helper. The script records its calls in seen and starts no VM.
type commandTrial struct {
	statusCommand
	ctx                        context.Context
	root, base, bundle, inputs string
	project, seen, staged      string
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
	s.statusCommand = statusCommand{op: op, limit: time.Minute, stop: 5 * time.Second, stage: func(_, dir string, _ [32]byte) error {
		s.staged = dir
		// Append, so that a second call would show.
		record := fmt.Sprintf("#!/bin/sh\nseen='%s'\nprintf '%%s\\n' \"$@\" >>\"$seen/args\"\n/bin/cat >>\"$seen/input\"\n", s.seen)
		return os.WriteFile(filepath.Join(dir, probeCommand), []byte(record+script+"\n"), 0500)
	}}
	return s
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
	args := strings.Join([]string{s.op.command, "-boot-inputs", s.inputs, s.root, s.base}, "\n") + "\n"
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
		{"create and read answers", commandStored + "; " + commandVerified, ErrStatusUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) { checkTranscript(t, statusRead, tc.script, tc.want) })
	}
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
			data, err := os.ReadFile(ready)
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
	} {
		s := newCommandTrial(t, tc.op, "/bin/chmod 0500 .\n"+tc.script)
		err := s.call()
		if chmod := os.Chmod(s.staged, 0700); chmod != nil {
			t.Fatal(chmod)
		}
		if remove := os.RemoveAll(s.staged); remove != nil {
			t.Fatal(remove)
		}
		for _, outcome := range []error{ErrStatusCleanup, errStatusRefused, ErrStatusUnknown} {
			if errors.Is(err, outcome) != (outcome == tc.want) {
				t.Errorf("%s: got %v, want %v", tc.op.command, err, tc.want)
			}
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
