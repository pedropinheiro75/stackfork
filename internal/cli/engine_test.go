package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	engineJobUsage     = "stackfork: usage: stackfork engine serve-job BUNDLE SHA256 BOOT_INPUTS\n"
	engineHelloUsage   = "stackfork: usage: stackfork engine serve-hello BUNDLE SHA256 BOOT_INPUTS BLOBS\n"
	engineAllUsage     = "stackfork: usage: stackfork engine serve-job BUNDLE SHA256 BOOT_INPUTS\n       stackfork engine serve-hello BUNDLE SHA256 BOOT_INPUTS BLOBS\n"
	engineJobRefused   = "stackfork: guest job endpoint not started. Check the bundle, its SHA-256 and the boot inputs\n"
	engineHelloRefused = "stackfork: guest job endpoint not started. Check the bundle, its SHA-256, the boot inputs and the image files\n"
)

// The command has two fixed forms. No refusal repeats what the caller typed.
func TestEngineArguments(t *testing.T) {
	// Any use of the state, a checkout or Docker would fail or leave a file.
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "")
	t.Chdir(home)
	dir := filepath.Join(home, "missing")
	pin := fmt.Sprintf("%064x", 1)
	refuse := func(want string, args ...string) {
		t.Helper()
		out, stderr, code := runCLI(t, args...)
		checkEngineOutput(t, fmt.Sprintf("refusal of %d arguments", len(args)), engineOutput{out, stderr, code}, engineOutput{"", want, 1})
	}
	refuse(engineAllUsage, "engine")
	refuse(engineAllUsage, "engine", "--help", "private-input")
	for _, form := range []struct {
		valid          []string
		usage, refused string
		paths          []int
	}{
		{[]string{"engine", "serve-job", dir, pin, dir}, engineJobUsage, engineJobRefused, []int{2, 4}},
		{[]string{"engine", "serve-hello", dir, pin, dir, dir}, engineHelloUsage, engineHelloRefused, []int{2, 4, 5}},
	} {
		valid := form.valid
		with := func(i int, value string) []string {
			args := slices.Clone(valid)
			args[i] = value
			return args
		}
		for n := 2; n < len(valid); n++ {
			refuse(form.usage, valid[:n]...)
		}
		refuse(form.usage, append(slices.Clone(valid), "private-input")...)
		refuse(engineAllUsage, append([]string{"--root", dir}, valid...)...)
		refuse(form.usage, append(slices.Clone(valid), "--instance", "private-input")...)
		refuse(engineAllUsage, append([]string{"private-input"}, valid...)...)
		refuse(form.usage, slices.Insert(slices.Clone(valid), 2, "--")...)
		refuse(form.usage, append(slices.Clone(valid), "--help")...)
		for _, verb := range []string{"serve", "run", "private-input", "serve-job=1", "Serve-job", "--serve-job", "serve-hello-world", "Serve-hello", ""} {
			refuse(engineAllUsage, with(1, verb)...)
		}
		for _, i := range form.paths {
			for _, path := range []string{"", ".", "missing", "--secret", dir + "/", dir + "/../missing", "//" + dir} {
				refuse(form.usage, with(i, path)...)
			}
		}
		for _, pin := range []string{"", "bad", strings.Repeat("1", 63), strings.Repeat("1", 65), "sha256:" + strings.Repeat("1", 64)} {
			refuse(form.usage, with(3, pin)...)
		}
		for _, pin := range []string{strings.Repeat("g", 64), "sha256:" + strings.Repeat("1", 57)} {
			refuse("stackfork: invalid guest job SHA-256\n", with(3, pin)...)
		}
		if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
			refuse(form.refused, valid...)
		} else {
			refuse("stackfork: engine "+valid[1]+" requires an Apple silicon Mac\n", valid...)
		}
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatal("the command changed the home directory", len(entries))
	}
}

func TestEngineHelp(t *testing.T) {
	const job, hello = "stackfork engine serve-job BUNDLE SHA256 BOOT_INPUTS", "stackfork engine serve-hello BUNDLE SHA256 BOOT_INPUTS BLOBS"
	for _, tc := range []struct {
		usage string
		args  []string
	}{
		{job + "\n       " + hello, []string{"engine"}},
		{job, []string{"engine", "serve-job"}},
		{hello, []string{"engine", "serve-hello"}},
	} {
		want := "Usage: " + tc.usage + "\n\n" + commandSummary("engine") + "\n\nFull reference: references/commands.md, or `stackfork help`.\n"
		for _, option := range []string{"--help", "-h"} {
			args := append(slices.Clone(tc.args), option)
			out, stderr, code := runCLI(t, args...)
			checkEngineOutput(t, fmt.Sprintf("help with %d arguments", len(args)), engineOutput{out, stderr, code}, engineOutput{want, "", 0})
		}
	}
}

type engineOutput struct {
	stdout, stderr string
	code           int
}

// checkEngineOutput reports only the case, the exit code and the sizes. The
// output of a faulty command could repeat an argument or a private path.
func checkEngineOutput(t *testing.T, name string, got, want engineOutput) {
	t.Helper()
	if got != want {
		t.Errorf("%s: exit %d with %d and %d bytes, want exit %d with %d and %d bytes",
			name, got.code, len(got.stdout), len(got.stderr), want.code, len(want.stdout), len(want.stderr))
	}
}

// TestEngineDiagnostics forces each kind of mismatch in a child test with
// synthetic private text. The report of the failure must not have it.
func TestEngineDiagnostics(t *testing.T) {
	const variable = "STACKFORK_ENGINE_DIAGNOSTICS"
	const private = "sentinel-bf0e4bc0"
	usage := engineOutput{"", engineJobUsage, 1}
	cases := []struct {
		name string
		got  engineOutput
	}{
		{"stdout", engineOutput{private, engineJobUsage, 1}},
		{"stderr", engineOutput{"", engineJobUsage + private, 1}},
		{"code", engineOutput{private, private, 0}},
	}
	if name := os.Getenv(variable); name != "" {
		for _, tc := range cases {
			if tc.name == name {
				checkEngineOutput(t, tc.name, tc.got, usage)
			}
		}
		return
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestEngineDiagnostics$", "-test.v")
			cmd.Env = append(os.Environ(), variable+"="+tc.name)
			out, _ := cmd.CombinedOutput()
			if !bytes.Contains(out, []byte("--- FAIL: TestEngineDiagnostics")) {
				t.Fatal("the check did not fail", len(out))
			}
			if bytes.Contains(out, []byte(private)) {
				t.Fatal("the report has private text", len(out))
			}
			if want := fmt.Sprintf("%s: exit %d with %d and %d bytes", tc.name, tc.got.code, len(tc.got.stdout), len(tc.got.stderr)); !bytes.Contains(out, []byte(want)) {
				t.Fatal("the report doesn't identify the mismatch", len(out))
			}
		})
	}
}
