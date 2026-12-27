package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
)

const (
	guestStatusFields      = "0f1e2d3c4b5a 70001 failed\n" // the fields of guestStatusRecord
	guestStatusUnprepared  = "stackfork: guest status record not prepared. Send REVISION BUILD RESULT as one line and close the input within five seconds\n"
	guestStatusNotPrinted  = "stackfork: guest status record not printed. Discard any output\n"
	guestStatusRecordUsage = "stackfork: usage: stackfork doctor --guest-status-record\n"
)

func TestGuestStatusRecordValues(t *testing.T) {
	for _, tc := range []struct {
		line, want string
		record     buildstatus.Record
	}{
		{"1a2b3c4d5e6f 128 passed\n", "01011a2b3c4d5e6f0000008000000000", buildstatus.Record{Revision: "1a2b3c4d5e6f", Build: 128, Result: "passed"}},
		{guestStatusFields, guestStatusRecord, buildstatus.Record{Revision: "0f1e2d3c4b5a", Build: 70001, Result: "failed"}},
		{"000000000001 1 passed\n", "01010000000000010000000100000000", buildstatus.Record{Revision: "000000000001", Build: 1, Result: "passed"}},
		{"ffffffffffff 4294967295 failed\n", "0102ffffffffffffffffffff00000000", buildstatus.Record{Revision: "ffffffffffff", Build: 4294967295, Result: "failed"}},
	} {
		var out, stderr bytes.Buffer
		code := printGuestStatusRecord(iotest.OneByteReader(strings.NewReader(tc.line)), &out, &stderr)
		if code != 0 || out.String() != tc.want || stderr.Len() != 0 {
			t.Errorf("%q: %d %q %q", tc.line, code, &out, &stderr)
		}
		if r, err := buildstatus.ParseRecord(out.String()); err != nil || r != tc.record {
			t.Errorf("%q does not parse back: %v %v", tc.line, r, err)
		}
	}
}

func TestGuestStatusRecordRefusesInput(t *testing.T) {
	refuse := func(name string, in io.Reader) {
		t.Helper()
		var out, stderr bytes.Buffer
		if code := printGuestStatusRecord(in, &out, &stderr); code != 1 || out.Len() != 0 || stderr.String() != guestStatusUnprepared {
			t.Errorf("%s: %d %q %q", name, code, &out, &stderr)
		}
	}
	const valid, longest = "1a2b3c4d5e6f 128 passed\n", "ffffffffffff 4294967295 passed\n"
	for _, line := range []string{
		"", "\n", "1a2b3c4d5e6f\n", "1a2b3c4d5e6f 128\n", guestStatusRecord, guestStatusRecord + "\n",
		// Line ends and extra bytes.
		strings.TrimSuffix(valid, "\n"), "1a2b3c4d5e6f 128 passed\r\n", valid + "\n", valid + "x", valid + valid, "\n" + valid,
		strings.TrimSuffix(longest, "\n"), longest + "\n", longest + "x", longest + longest,
		// Separators.
		" " + valid, "1a2b3c4d5e6f  128 passed\n", "1a2b3c4d5e6f 128  passed\n", "1a2b3c4d5e6f 128 passed \n",
		"1a2b3c4d5e6f\t128 passed\n", "1a2b3c4d5e6f 128\tpassed\n", "1a2b3c4d5e6f\u00a0128 passed\n", "1a2b3c4d5e6f 128 passed x\n",
		// Revision.
		"000000000000 128 passed\n", "1A2B3C4D5E6F 128 passed\n", "1a2b3c4d5e6 128 passed\n", "1a2b3c4d5e6f7 128 passed\n",
		"1a2b3c4d5e6g 128 passed\n", " 128 passed\n",
		// Build number.
		"1a2b3c4d5e6f 0 passed\n", "1a2b3c4d5e6f 0128 passed\n", "1a2b3c4d5e6f +128 passed\n", "1a2b3c4d5e6f -1 passed\n",
		"1a2b3c4d5e6f 0x80 passed\n", "1a2b3c4d5e6f 1_28 passed\n", "1a2b3c4d5e6f 1.0 passed\n", "1a2b3c4d5e6f 4294967296 passed\n",
		"1a2b3c4d5e6f 99999999999 passed\n", "1a2b3c4d5e6f \u0661 passed\n",
		// Result.
		"1a2b3c4d5e6f 128 Passed\n", "1a2b3c4d5e6f 128 pass\n", "1a2b3c4d5e6f 128 \n", "1a2b3c4d5e6f 128 passed\x00\n",
	} {
		refuse(line, strings.NewReader(line))
	}

	broken := iotest.ErrReader(errors.New("private"))
	refuse("read error", broken)
	refuse("read error after a whole line", io.MultiReader(strings.NewReader(valid), broken))
	// The first byte past the longest line is enough. Never read on.
	refuse("read past the limit", io.MultiReader(strings.NewReader(longest+"x"), readerFunc(func([]byte) (int, error) {
		t.Error("read past the extra byte")
		return 0, io.EOF
	})))
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestGuestStatusRecordInputLimit(t *testing.T) {
	for _, tc := range []struct {
		name, input  string
		eof, elapsed time.Duration
		ok           bool
	}{
		{"in time", guestStatusFields, 4 * time.Second, 4 * time.Second, true},
		{"nothing", "", time.Minute, 5 * time.Second, false},
		{"partial line", "0f1e2d3c4b5a 70001", time.Minute, 5 * time.Second, false},
		{"late EOF", guestStatusFields, 6 * time.Second, 5 * time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				in, w := io.Pipe()
				go func() {
					io.WriteString(w, tc.input)
					time.Sleep(tc.eof)
					w.Close()
				}()
				var out, stderr bytes.Buffer
				start := time.Now()
				code := printGuestStatusRecord(in, &out, &stderr)
				if elapsed := time.Since(start); elapsed != tc.elapsed {
					t.Errorf("took %s, want %s", elapsed, tc.elapsed)
				}
				// Input that completes after the refusal must print nothing.
				time.Sleep(2 * time.Minute)
				synctest.Wait()
				wantCode, wantOut, wantErr := 1, "", guestStatusUnprepared
				if tc.ok {
					wantCode, wantOut, wantErr = 0, guestStatusRecord, ""
				}
				if code != wantCode || out.String() != wantOut || stderr.String() != wantErr {
					t.Errorf("unexpected result: %d %q %q", code, &out, &stderr)
				}
			})
		})
	}
}

// Nobody reads these pipes, so every write blocks.
func TestGuestStatusRecordOutputLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, stalled := io.Pipe()
		defer r.Close()
		var stderr bytes.Buffer
		start := time.Now()
		code := printGuestStatusRecord(strings.NewReader(guestStatusFields), stalled, &stderr)
		if elapsed := time.Since(start); code != 1 || stderr.String() != guestStatusNotPrinted || elapsed != 5*time.Second {
			t.Errorf("stalled stdout: %d %q after %s", code, &stderr, elapsed)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		r, stalled := io.Pipe()
		defer r.Close()
		var out bytes.Buffer
		start := time.Now()
		code := printGuestStatusRecord(strings.NewReader("hidden"), &out, stalled)
		if elapsed := time.Since(start); code != 1 || out.Len() != 0 || elapsed != 5*time.Second {
			t.Errorf("stalled stderr: %d %q after %s", code, &out, elapsed)
		}
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestGuestStatusRecordFailedWrite(t *testing.T) {
	for name, write := range map[string]writerFunc{
		"short":   func(p []byte) (int, error) { return len(p) - 1, nil },
		"empty":   func([]byte) (int, error) { return 0, nil },
		"error":   func([]byte) (int, error) { return 0, errors.New("private") },
		"partial": func(p []byte) (int, error) { return len(p) / 2, errors.New("private") },
	} {
		var stderr bytes.Buffer
		if code := printGuestStatusRecord(strings.NewReader(guestStatusFields), write, &stderr); code != 1 || stderr.String() != guestStatusNotPrinted {
			t.Errorf("%s: %d %q", name, code, &stderr)
		}
	}
}

// A malformed call must not read the fields, repeat a value or reach another
// action. The home directory stays empty.
func TestGuestStatusRecordArguments(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdin := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = stdin
		r.Close()
	})
	_, err = w.WriteString(guestStatusFields)
	if err := errors.Join(err, w.Close()); err != nil {
		t.Fatal(err)
	}

	const option = guestStatusRecordOption
	calls := [][]string{
		{option},
		{option, "doctor"},
		{option + "=hidden"},
		{"doctor", option + "=hidden"},
		{"doctor", option + "="},
		{"doctor", "-guest-status-record"},
		{"doctor", "-guest-status-record=hidden"},
		{"doctor", option, option},
		{"doctor", option, option + "=hidden"},
		{"doctor", option, "hidden"},
		{"doctor", option, "0f1e2d3c4b5a", "70001", "failed"},
		{"doctor", "hidden", option},
		{"doctor", option, "--free-space"},
		{"doctor", "--free-space", option},
		{"doctor", option, "--help"},
		{"doctor", option, "--secret", "hidden"},
		{"doctor", "--secret", option},
		{"--root", dir, "doctor", option},
		{"doctor", option, "--state-dir", dir},
	}
	for _, other := range []string{
		"--guest-prepare", "--guest-check", "--guest-probe", "--guest-idle",
		"--guest-recoverable", "--guest-recover", "--guest-handoff", "--guest-checkpoint",
		guestStatusPrepare, guestStatusCheck, guestStatusCreate, guestStatusRead, guestStatusServe,
	} {
		calls = append(calls, []string{"doctor", option, other, dir}, []string{"doctor", other, dir, option})
	}
	for _, args := range calls {
		if out, stderr, code := runCLI(t, args...); code != 1 || out != "" || stderr != guestStatusRecordUsage {
			t.Errorf("unexpected result for %v: %d %q %q", args, code, out, stderr)
		}
	}
	// The bare name as the value of a global flag does not select this option.
	const checkUsage = "stackfork: usage: stackfork doctor --guest-status-check ROOT STATE_DIR\n"
	for _, global := range [][]string{
		{"--root", "sample"},
		{"--root", "guest-status-record"},
		{"--root", "guest-status-record=hidden"},
		{"--secret", "guest-status-record=hidden"},
	} {
		for _, args := range [][]string{
			append(slices.Clone(global), "doctor", guestStatusCheck),
			append([]string{"doctor", guestStatusCheck}, global...),
		} {
			if out, stderr, code := runCLI(t, args...); code != 1 || out != "" || stderr != checkUsage {
				t.Errorf("unexpected result for %v: %d %q %q", args, code, out, stderr)
			}
		}
	}
	// Another action keeps its own arguments.
	if out, stderr, code := runCLI(t, "version", option); code != 0 || !strings.HasPrefix(out, "stackfork version ") || stderr != "" {
		t.Errorf("version: %d %q %q", code, out, stderr)
	}
	if left, err := io.ReadAll(r); err != nil || string(left) != guestStatusFields {
		t.Errorf("a refusal read the fields: %q %v", left, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("a refusal wrote files: %v %v", entries, err)
	}
}

// These run a real process, so they also cover SIGPIPE.
func TestGuestStatusRecordProcess(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	command := func() (*exec.Cmd, *bytes.Buffer) {
		var stderr bytes.Buffer
		cmd := exec.Command(self, "doctor", guestStatusRecordOption)
		cmd.Dir = home // no checkout
		cmd.Env = append(os.Environ(), guestStatusProcess+"=1", "HOME="+home, "PATH=")
		cmd.Stdin, cmd.Stderr = strings.NewReader(guestStatusFields), &stderr
		return cmd, &stderr
	}

	cmd, stderr := command()
	if out, err := cmd.Output(); err != nil || string(out) != guestStatusRecord || stderr.Len() != 0 {
		t.Errorf("valid fields: %v %q %q", err, out, stderr)
	}

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.Close() // no reader is left before the process starts
	cmd, stderr = command()
	cmd.Stdout = w
	err = cmd.Run()
	w.Close()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || stderr.String() != guestStatusNotPrinted {
		t.Errorf("closed pipe: %v %q", err, stderr)
	}

	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Errorf("the command wrote files: %v %v", entries, err)
	}
}
