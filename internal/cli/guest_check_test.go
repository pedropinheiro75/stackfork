package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

func TestGuestCheckArguments(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	for _, args := range [][]string{
		{"doctor", "--guest-check"},
		{"doctor", "--guest-check", dir, "."},
		{"doctor", "--guest-check", dir, dir, "--free-space"},
		{"doctor", "--guest-check", dir, dir, "--secret", "private"},
		{"--root", dir, "doctor", "--guest-check", dir, dir},
		{"doctor", "--guest-check", dir, dir, "--guest-check"},
	} {
		out, stderr, code := runCLI(t, args...)
		if code == 0 || out != "" || stderr != "stackfork: usage: stackfork doctor --guest-check ROOT STATE_DIR\n" {
			t.Fatalf("unexpected result for %v: %d %q %q", args, code, out, stderr)
		}
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		out, stderr, code := runCLI(t, "doctor", "--guest-check", dir, dir)
		if code == 0 || out != "" || stderr != "stackfork: the guest API trial requires an Apple silicon Mac\n" {
			t.Fatalf("unsupported platform: %d %q %q", code, out, stderr)
		}
	}
}

func TestGuestCheckPrepared(t *testing.T) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("guest API trial needs an Apple silicon Mac")
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, base := filepath.Join(tmp, "sample"), filepath.Join(tmp, "state")
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, project)
	for _, path := range []string{filepath.Join(root, ".git"), dir} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	fixture := filepath.Join(moduleRoot(t), "internal", "engine", "composeplan", "testdata")
	source := read(filepath.Join(fixture, "compose.yaml"))
	model, err := compose.DecodeJSON(read(filepath.Join(fixture, "rendered.json")))
	if err != nil {
		t.Fatal(err)
	}
	isolated, err := compose.Isolate(model, root, project, "")
	if err != nil {
		t.Fatal(err)
	}
	api := isolated.(map[string]any)["services"].(map[string]any)["api"].(map[string]any)
	api["ports"].([]any)[0].(map[string]any)["published"] = "23456"
	snapshot, err := json.Marshal(isolated)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "compose.yaml")
	manifest := filepath.Join(dir, "manifest.json")
	write(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"))
	write(file, source)
	write(filepath.Join(dir, "compose.json"), snapshot)
	m := state.Manifest{Project: project, Root: root, Branch: "main", Hostname: "stable.localhost", Files: []string{file},
		Inputs:       map[string]string{file: fmt.Sprintf("%x", sha256.Sum256(source))},
		ConfigSHA256: fmt.Sprintf("%x", sha256.Sum256(snapshot)),
		Ports:        []state.PortAlloc{{Service: "api", Target: 18080, Host: 23456}}}
	if err := state.WritePrivate(manifest, m); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	t.Setenv("HOME", tmp)
	check := func(r string, ok bool) {
		t.Helper()
		before := string(read(manifest))
		out, stderr, code := runCLI(t, "doctor", "--guest-check", r, base)
		if ok {
			if code != 0 || stderr != "" || out != "Prepared guest API at 127.0.0.1:23456. Startup was not checked.\n" {
				t.Fatalf("valid input: %d %q %q", code, out, stderr)
			}
		} else if code == 0 || out != "" || stderr != "stackfork: checkout does not match the prepared guest API trial\n" {
			t.Fatalf("invalid input: %d %q %q", code, out, stderr)
		}
		if string(read(manifest)) != before {
			t.Fatal("changed the manifest")
		}
	}
	check(root, true)
	link := filepath.Join(tmp, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	check(link, false)
	write(file, append(source, ' '))
	check(root, false)
	write(file, source)
	write(filepath.Join(dir, "compose.json"), []byte("{}"))
	check(root, false)
	write(filepath.Join(dir, "compose.json"), snapshot)
	m.Secrets = map[string]string{"token": "private"}
	if err := state.WritePrivate(manifest, m); err != nil {
		t.Fatal(err)
	}
	check(root, false)
	write(manifest, make([]byte, 1<<20+1))
	check(root, false)
}

func TestGuestProbeArguments(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	pin := fmt.Sprintf("%064x", 1)
	valid := []string{"doctor", "--guest-probe", dir, dir, dir, pin, dir}
	for _, args := range [][]string{
		valid[:6],
		append(append([]string{}, valid...), "--free-space"),
		append([]string{"--root", dir}, valid...),
		{"doctor", "--guest-probe", dir, ".", dir, pin, dir},
		{"doctor", "--guest-probe", dir, dir, dir, "wrong", dir},
		{"doctor", "--guest-probe", dir, dir, dir, pin, "--secret"},
	} {
		out, stderr, code := runCLI(t, args...)
		if code == 0 || out != "" || stderr != "stackfork: usage: stackfork doctor --guest-probe ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS\n" {
			t.Fatalf("unexpected result: %d %q %q", code, out, stderr)
		}
	}
	want := "stackfork: the guest API trial requires an Apple silicon Mac\n"
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		want = "stackfork: guest API probe failed\n"
	}
	if out, stderr, code := runCLI(t, valid...); code == 0 || out != "" || stderr != want {
		t.Fatalf("unexpected result: %d %q %q", code, out, stderr)
	}
}

func TestGuestIdleArguments(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	pin := fmt.Sprintf("%064x", 1)
	valid := []string{"doctor", "--guest-idle", dir, dir, dir, pin, dir}
	for _, args := range [][]string{
		valid[:6],
		append(append([]string{}, valid...), "--free-space"),
		append(append([]string{}, valid...), "--guest-probe"),
		append([]string{"--state-dir", dir}, valid...),
		{"doctor", "--guest-idle", dir, dir, dir, "wrong", dir},
	} {
		out, stderr, code := runCLI(t, args...)
		if code == 0 || out != "" || !strings.HasPrefix(stderr, "stackfork: usage: stackfork doctor --guest-") {
			t.Fatalf("unexpected result: %d %q %q", code, out, stderr)
		}
	}
	want := "stackfork: the guest API trial requires an Apple silicon Mac\n"
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		want = "stackfork: guest API idle trial failed\n"
	}
	if out, stderr, code := runCLI(t, valid...); code == 0 || out != "" || stderr != want {
		t.Fatalf("unexpected result: %d %q %q", code, out, stderr)
	}
}

func TestGuestIdleReadURLArguments(t *testing.T) {
	checkReadURLOption(t, "--guest-idle")
}

func TestGuestRecoverableReadURLArguments(t *testing.T) {
	checkReadURLOption(t, "--guest-recoverable")
}

func checkReadURLOption(t *testing.T, mode string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	pin := fmt.Sprintf("%064x", 1)
	args := func(flags ...string) []string {
		return append(append([]string{"doctor"}, flags...), dir, dir, dir, pin, dir)
	}
	want := "stackfork: the guest API trial requires an Apple silicon Mac\n"
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		want = "stackfork: guest API idle trial failed\n"
	}
	if out, stderr, code := runCLI(t, args(mode, "--read-url")...); code == 0 || out != "" || stderr != want {
		t.Fatalf("unexpected result: %d %q %q", code, out, stderr)
	}
	options := " [--read-url]"
	if mode == "--guest-idle" {
		options = " [--read-url [--checkpoint-after N]]"
	}
	usage := "stackfork: usage: stackfork doctor " + mode + options + " ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS\n"
	for _, invocation := range [][]string{
		{"doctor", mode, "--read-url"},
		args(mode, "--read-url")[:7],
		args(mode, "--read-url", "--read-url"),
		args(mode, "--read-url", "--recoverable"),
		args(mode, "--recoverable", "--read-url"),
		args(mode, "--recoverable"),
		args(mode, "--checkpoint-after", "2"),
		args(mode, "--read-url", "--checkpoint-after", "2", "--recoverable"),
		args(mode, "--read-url", "--recoverable", "--checkpoint-after", "2"),
		args(mode, "--read-url", "--guest-handoff"),
		args(mode, "--read-url", "verify"),
		args(mode, "--read-url=1"),
		args(mode, "--read-url="),
		args(mode, "-read-url"),
		args(mode, "private-input"),
		args("--read-url", mode),
		append(args(mode), "--read-url"),
		append(args(mode, "--read-url"), "private-input"),
		append([]string{"--root", dir}, args(mode, "--read-url")...),
		{"doctor", mode, "--read-url", ".", dir, dir, pin, dir},
		{"doctor", mode, "--read-url", dir, ".", dir, pin, dir},
		{"doctor", mode, "--read-url", dir, dir, ".", pin, dir},
		{"doctor", mode, "--read-url", dir, dir, dir, "bad", dir},
		{"doctor", mode, "--read-url", dir, dir, dir, pin, "."},
	} {
		if out, stderr, code := runCLI(t, invocation...); code == 0 || out != "" || stderr != usage {
			t.Errorf("unexpected idle read URL syntax result: %d %q %q", code, out, stderr)
		}
	}
	if mode != "--guest-idle" {
		if out, stderr, code := runCLI(t, args(mode, "--read-url", "--checkpoint-after", "2")...); code == 0 || out != "" || stderr != usage {
			t.Errorf("%s accepted a checkpoint: %d %q %q", mode, code, out, stderr)
		}
	}
	// Without a handoff only the idle and recoverable trials take the option.
	for _, mode := range []string{"--guest-probe", "--guest-recover", "--guest-checkpoint"} {
		if out, stderr, code := runCLI(t, args(mode, "--read-url")...); code == 0 || out != "" || !strings.HasPrefix(stderr, "stackfork: usage: stackfork doctor "+mode+" ") {
			t.Errorf("%s accepted a read URL: %d %q %q", mode, code, out, stderr)
		}
	}
}

func TestGuestRecoveryAndHandoffArguments(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	pin := fmt.Sprintf("%064x", 1)
	for _, flag := range []string{"--guest-recoverable", "--guest-recover", "--guest-handoff"} {
		t.Run(flag, func(t *testing.T) {
			valid := []string{"doctor", flag, dir, dir, dir, pin, dir}
			for _, args := range [][]string{
				valid[:6],
				append(append([]string{}, valid...), "private-input"),
				append([]string{"--root", dir}, valid...),
				{"doctor", flag, dir, dir, dir, pin, "."},
				{"doctor", flag, dir, dir, dir, "bad", dir},
			} {
				out, stderr, code := runCLI(t, args...)
				usage := flag
				if flag == "--guest-handoff" {
					usage += " [--recoverable | --read-url [--recoverable | --checkpoint-after N]]"
				} else if flag == "--guest-recover" {
					usage += " [verify | cancel]"
				} else {
					usage += " [--read-url]"
				}
				want := "stackfork: usage: stackfork doctor " + usage + " ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS\n"
				if code == 0 || out != "" || stderr != want {
					t.Fatalf("unexpected usage: %d %q %q", code, out, stderr)
				}
			}
			want := "stackfork: the guest API trial requires an Apple silicon Mac\n"
			if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
				want = "stackfork: guest API recovery failed\n"
				if flag == "--guest-handoff" {
					want = "stackfork: guest API handoff failed\n"
				}
				if flag == "--guest-recoverable" {
					want = "stackfork: guest API idle trial failed\n"
				}
			}
			if out, stderr, code := runCLI(t, valid...); code == 0 || out != "" || stderr != want {
				t.Fatalf("unexpected result: %d %q %q", code, out, stderr)
			}
		})
	}
}

func TestGuestRecoverVerifyArguments(t *testing.T) {
	checkRecoverAction(t, "verify", "guest API recovery receipt not verified")
}

func TestGuestRecoverCancelArguments(t *testing.T) {
	checkRecoverAction(t, "cancel", "guest API recovery cancellation not confirmed")
}

func checkRecoverAction(t *testing.T, action, failure string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	pin := fmt.Sprintf("%064x", 1)
	paths := []string{dir, dir, dir, pin, dir}
	args := func(flags ...string) []string {
		return append(append([]string{"doctor"}, flags...), paths...)
	}
	want := "stackfork: the guest API trial requires an Apple silicon Mac\n"
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		want = "stackfork: " + failure + "\n"
	}
	if out, stderr, code := runCLI(t, args("--guest-recover", action)...); code == 0 || out != "" || stderr != want {
		t.Fatalf("unexpected result: %d %q %q", code, out, stderr)
	}
	const usage = "stackfork: usage: stackfork doctor --guest-recover [verify | cancel] ROOT STATE_DIR BUNDLE SHA256 BOOT_INPUTS\n"
	for _, invocation := range [][]string{
		{"doctor", "--guest-recover", action},
		args("--guest-recover", action)[:7],
		args("--guest-recover", action, action),
		args("--guest-recover", "verify", "cancel"),
		args("--guest-recover", "cancel", "verify"),
		args("--guest-recover", strings.ToUpper(action[:1])+action[1:]),
		args("--guest-recover", "--"+action),
		args("--guest-recover", action+"=1"),
		args("--guest-recover", action+"-recovery"),
		args("--guest-recover", ""),
		args("--guest-recover", "resume"),
		args("--guest-recover", "private-input"),
		args(action, "--guest-recover"),
		append(args("--guest-recover"), action),
		// The receipt goes only to standard input.
		append(args("--guest-recover", action), "private-input"),
		append([]string{"--root", dir}, args("--guest-recover", action)...),
		{"doctor", "--guest-recover", action, ".", dir, dir, pin, dir},
		{"doctor", "--guest-recover", action, dir, ".", dir, pin, dir},
		{"doctor", "--guest-recover", action, dir, dir, ".", pin, dir},
		{"doctor", "--guest-recover", action, dir, dir, dir, "bad", dir},
		{"doctor", "--guest-recover", action, dir, dir, dir, pin, "."},
	} {
		if out, stderr, code := runCLI(t, invocation...); code == 0 || out != "" || stderr != usage {
			t.Errorf("unexpected %s syntax result: %d %q %q", action, code, out, stderr)
		}
	}
	// No other trial takes the word in this position.
	for _, mode := range []string{"--guest-recoverable", "--guest-idle", "--guest-probe", "--guest-handoff"} {
		if out, stderr, code := runCLI(t, args(mode, action)...); code == 0 || out != "" || !strings.HasPrefix(stderr, "stackfork: usage: stackfork doctor "+mode+" ") {
			t.Errorf("%s accepted %s: %d %q %q", mode, action, code, out, stderr)
		}
	}
}

func TestGuestHandoffOptions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	paths := []string{dir, dir, dir, fmt.Sprintf("%064x", 1), dir}
	args := func(flags ...string) []string {
		return append(append([]string{"doctor"}, flags...), paths...)
	}
	want := "stackfork: the guest API trial requires an Apple silicon Mac\n"
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		want = "stackfork: guest API handoff failed\n"
	}
	for _, invocation := range [][]string{
		args("--guest-handoff", "--read-url"),
		args("--guest-handoff", "--recoverable"),
		args("--guest-handoff", "--read-url", "--recoverable"),
	} {
		if out, stderr, code := runCLI(t, invocation...); code == 0 || out != "" || stderr != want {
			t.Errorf("handoff options: %d %q %q", code, out, stderr)
		}
	}
	for _, invocation := range [][]string{
		args("--guest-handoff", "--read-url", "--read-url"),
		args("--guest-handoff", "--recoverable", "--recoverable"),
		args("--guest-handoff", "--recoverable", "--read-url"),
		args("--guest-handoff", "--read-url", "--guest-idle"),
		args("--guest-handoff", "--read-url")[:7],
		args("--guest-handoff", "--read-url", "--recoverable")[:8],
		args("--guest-handoff", "--read-url=1"),
		args("--guest-recover", "--recoverable"),
		args("--guest-probe", "--read-url"),
		args("--read-url", "--guest-handoff"),
		append(args("--guest-handoff"), "--read-url"),
	} {
		if out, stderr, code := runCLI(t, invocation...); code == 0 || out != "" || !strings.HasPrefix(stderr, "stackfork: usage: stackfork doctor --guest-") {
			t.Errorf("unexpected handoff syntax accepted: %d %q %q", code, out, stderr)
		}
	}
}

func TestGuestCheckpointOptions(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	args := func(flags ...string) []string {
		return append(append([]string{"doctor"}, flags...), dir, dir, dir, fmt.Sprintf("%064x", 1), dir)
	}
	for _, invocation := range [][]string{
		args("--guest-handoff", "--read-url", "--checkpoint-after", "2"),
		args("--guest-handoff", "--read-url", "--checkpoint-after", "4294967295"),
		args("--guest-idle", "--read-url", "--checkpoint-after", "2"),
		args("--guest-idle", "--read-url", "--checkpoint-after", "4294967295"),
		args("--guest-checkpoint", "verify"),
		args("--guest-checkpoint", "resume"),
		args("--guest-checkpoint", "cancel"),
	} {
		want := "stackfork: the guest API trial requires an Apple silicon Mac\n"
		if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
			want = "stackfork: guest API checkpoint failed\n"
			switch invocation[1] {
			case "--guest-handoff":
				want = "stackfork: guest API handoff failed\n"
			case "--guest-idle":
				want = "stackfork: guest API idle trial failed. Do not repeat its requests. Wait for any helper and launcher to exit. If you have a complete checkpoint line, send only its code on stdin to doctor --guest-checkpoint verify. Without that line, the trial cannot be resumed\n"
			}
		}
		if out, stderr, code := runCLI(t, invocation...); code != 1 || out != "" || stderr != want {
			t.Errorf("checkpoint options: %d %q %q", code, out, stderr)
		}
	}
	nonhex := args("--guest-idle", "--read-url", "--checkpoint-after", "2")
	nonhex[len(nonhex)-2] = strings.Repeat("g", 64)
	if out, stderr, code := runCLI(t, nonhex...); code != 1 || out != "" || stderr != "stackfork: invalid guest trial SHA-256\n" {
		t.Errorf("nonhex checkpoint digest: %d %q %q", code, out, stderr)
	}
	invalid := [][]string{
		args("--guest-checkpoint"),
		args("--guest-checkpoint", "private-input"),
		args("--guest-checkpoint", "recover"),
		args("--guest-checkpoint", "verify", "resume"),
		args("--guest-checkpoint", "resume")[:7],
		append(args("--guest-checkpoint", "cancel"), "private-input"),
		args("--guest-recover", "resume"),
	}
	for _, mode := range []string{"--guest-handoff", "--guest-idle"} {
		invalid = append(invalid,
			args(mode, "--checkpoint-after", "2"),
			args(mode, "--checkpoint-after", "2", "--read-url"),
			args("--checkpoint-after", "2", mode, "--read-url"),
			append(args(mode, "--read-url"), "--checkpoint-after", "2"),
			[]string{"doctor", mode, "--read-url", "--checkpoint-after"},
			args(mode, "--read-url", "--checkpoint-after"),
			args(mode, "--read-url", "--checkpoint-after=2"),
			args(mode, "--read-url", "--checkpoint-after", "2")[:9],
			args(mode, "--read-url", "--checkpoint-after", "2", "--recoverable"),
			args(mode, "--read-url", "--recoverable", "--checkpoint-after", "2"),
			args(mode, "--read-url", "--checkpoint-after", "2", "--checkpoint-after", "3"),
			args(mode, "--read-url", "--checkpoint-after", "2", "private-input"),
		)
		for _, n := range []string{"", "-1", "+2", "0", "1", "2.5", "4294967296", "--read-url", "private-input"} {
			invalid = append(invalid, args(mode, "--read-url", "--checkpoint-after", n))
		}
	}
	for _, invocation := range invalid {
		if out, stderr, code := runCLI(t, invocation...); code == 0 || out != "" || !strings.HasPrefix(stderr, "stackfork: usage: stackfork doctor --guest-") || strings.Contains(stderr, "private-input") {
			t.Errorf("unexpected checkpoint syntax result: %d %q %q", code, out, stderr)
		}
	}
}

func TestGuestPrepare(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(tmp, "home")
	root := filepath.Join(tmp, "sample$1")
	for _, path := range []string{home, filepath.Join(root, ".git")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", "")
	t.Setenv("STACKFORK_PORT_RANGE_START", "1")
	t.Setenv("STACKFORK_PORT_RANGE_END", "1")
	const opt = "--guest-prepare"
	for _, args := range [][]string{
		{"doctor", opt}, {"doctor", opt, "."}, {"doctor", opt, root, opt},
		{"doctor", opt, root, "--free-space"}, {"doctor", opt, root, "--secret", "hidden"},
		{"--state-dir", home, "doctor", opt, root}, {"doctor", opt, root, home},
	} {
		if out, stderr, code := runCLI(t, args...); code == 0 || out != "" || stderr != "stackfork: usage: stackfork doctor --guest-prepare ROOT\n" {
			t.Fatalf("invalid options: %d %q %q", code, out, stderr)
		}
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		out, stderr, code := runCLI(t, "doctor", opt, root)
		if code == 0 || out != "" || stderr != "stackfork: the guest API trial requires an Apple silicon Mac\n" {
			t.Fatalf("unsupported platform: %d %q %q", code, out, stderr)
		}
		return
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	reject := func(path string) {
		t.Helper()
		out, stderr, code := runCLI(t, "doctor", opt, path)
		if code == 0 || out != "" || stderr != "stackfork: cannot prepare the guest API trial\n" {
			t.Fatalf("invalid checkout: %d %q %q", code, out, stderr)
		}
	}
	head := filepath.Join(root, ".git", "HEAD")
	file := filepath.Join(root, "compose.yaml")
	source, err := os.ReadFile(filepath.Join(moduleRoot(t), "internal", "engine", "composeplan", "testdata", "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	write(file, source)
	write(head, []byte("ref: refs/heads/topic\n"))
	reject(root)
	write(head, []byte("ref: refs/heads/main\n"))
	write(file, append(source, []byte("# hidden\n")...))
	reject(root)
	write(file, source)
	link := filepath.Join(tmp, "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}
	reject(link)
	reject(root + "/.")
	check := func(base string) int {
		t.Helper()
		out, stderr, code := runCLI(t, "doctor", "--guest-check", root, base)
		var port int
		_, err := fmt.Sscanf(out, "Prepared guest API at 127.0.0.1:%d.", &port)
		if err != nil || code != 0 || stderr != "" || port < 20000 || port > 25999 {
			t.Fatalf("admission: %d %q %q", code, out, stderr)
		}
		return port
	}
	prepare := func() string {
		t.Helper()
		out, stderr, code := runCLI(t, "doctor", opt, root)
		base := strings.TrimSuffix(out, "\n")
		if code != 0 || stderr != "" || filepath.Dir(base) != "/private/tmp" || !strings.HasPrefix(filepath.Base(base), "sf-guest-state-") {
			t.Fatalf("prepare: %d %q %q", code, out, stderr)
		}
		t.Cleanup(func() { os.RemoveAll(base) })
		project, err := identity.ProjectName(root, "main")
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(base, project)
		for path, mode := range map[string]os.FileMode{
			base: os.ModeDir | 0700, dir: os.ModeDir | 0700,
			filepath.Join(dir, "manifest.json"): 0600, filepath.Join(dir, "compose.json"): 0600,
		} {
			if st, err := os.Lstat(path); err != nil || st.Mode() != mode {
				t.Fatalf("wrong private mode on %s: %v %v", path, st, err)
			}
		}
		return base
	}
	first := prepare()
	port := check(first)
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	second := prepare()
	if first == second || check(second) == port || check(first) != port {
		t.Fatal("reused a busy port or replaced an earlier preparation")
	}
	for path, count := range map[string]int{home: 0, root: 2} {
		if entries, err := os.ReadDir(path); err != nil || len(entries) != count {
			t.Fatalf("unexpected writes under %s: %v %v", path, entries, err)
		}
	}
}

func TestGuestAPIClosedOutput(t *testing.T) {
	root, _ := guestStatusCheckout(t)
	writeGuestFile(t, filepath.Join(root, "compose.yaml"), guestSample(t, "", "compose.yaml"))
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		t.Fatal(err)
	}
	// Remove a leaked directory even when an assertion below stops the test.
	// The project name includes a hash of this test's own temporary root.
	t.Cleanup(func() {
		for _, base := range guestStates(t, project) {
			os.RemoveAll(base)
		}
	})
	first := prepareGuestState(t, "--guest-prepare", root)
	check := []string{"doctor", "--guest-check", root, first}
	saved, _ := readGuestState(t, filepath.Join(first, project))
	ready := fmt.Sprintf("Prepared guest API at 127.0.0.1:%d. Startup was not checked.\n", saved.Ports[0].Host)
	accept := func() {
		t.Helper()
		if out, stderr, code := runCLI(t, check...); code != 0 || out != ready || stderr != "" {
			t.Fatalf("valid API state: %d %q %q", code, out, stderr)
		}
	}
	accept()
	before := guestTree(t, root, first)
	for _, tc := range []struct {
		name, want, output string
		args               []string
	}{
		{"prepare", "stackfork: cannot print the guest trial directory\n", "/private/tmp/sf-guest-state-", []string{"doctor", "--guest-prepare", root}},
		{"check", "stackfork: cannot print the guest API check\n", ready, check},
	} {
		unchanged := func(t *testing.T) {
			t.Helper()
			if got := guestStates(t, project); !reflect.DeepEqual(got, []string{first}) {
				t.Errorf("want only the earlier state %s, got %v", first, got)
			}
			if guestTree(t, root, first) != before {
				t.Error("changed the checkout or the earlier state")
			}
		}
		t.Run(tc.name+" with a closed pipe", func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			r.Close() // no reader is left before the process starts
			var stderr bytes.Buffer
			cmd := exec.Command(os.Args[0], tc.args...)
			cmd.Env = append(os.Environ(), guestStatusProcess+"=1")
			cmd.Stdout, cmd.Stderr = w, &stderr
			err = cmd.Run()
			w.Close()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || stderr.String() != tc.want {
				t.Errorf("unexpected result: %v %q", err, stderr.String())
			}
			unchanged(t)
		})
		t.Run(tc.name+" with a failing writer", func(t *testing.T) {
			var out refusedOutput
			var stderr bytes.Buffer
			code := Run(tc.args, &out, &stderr)
			if code != 1 || !strings.HasPrefix(out.String(), tc.output) || stderr.String() != tc.want {
				t.Errorf("unexpected result: %d %q %q", code, out.String(), stderr.String())
			}
			unchanged(t)
		})
	}
	accept()
}
