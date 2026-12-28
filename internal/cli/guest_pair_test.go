package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

const (
	guestPair        = "--guest-pair"
	guestPairUsage   = "stackfork: usage: stackfork doctor --guest-pair [save | idle | reopen | verify | serve 1-4 | warm 1-4] ROOT_A STATE_A ROOT_B STATE_B BUNDLE SHA256 BOOT_INPUTS\n"
	guestPairRefused = "stackfork: guest API pair refused, this call used neither preparation\n"
	guestPairFailed  = "stackfork: guest API pair failed. Do not use these two preparations again\n"
	guestPairClosed  = "stackfork: guest API pair not reopened, this call changed neither preparation\n"
	guestPairUnread  = "stackfork: guest API pair not served, this call changed neither preparation\n"
	guestPairUnsure  = "stackfork: guest API pair not verified, this call changed neither preparation. Repeat only verify\n"
)

func TestGuestPairArguments(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", "")
	pin := fmt.Sprintf("%064x", 1)
	valid := []string{"doctor", guestPair, dir, dir, dir, dir, dir, pin, dir}
	refuse := func(want string, args ...string) {
		t.Helper()
		if out, stderr, code := runCLI(t, args...); code != 1 || out != "" || stderr != want {
			t.Errorf("unexpected result for %d arguments: %d %q %q", len(args), code, out, stderr)
		}
	}
	with := func(i int, value string) []string {
		args := slices.Clone(valid)
		args[i] = value
		return args
	}
	refuse(guestPairUsage, "doctor", guestPair)
	refuse(guestPairUsage, valid[:8]...)
	// One preparation is the form of the other trials.
	refuse(guestPairUsage, "doctor", guestPair, dir, dir, dir, pin, dir)
	refuse(guestPairUsage, append(slices.Clone(valid), "private-input")...)
	refuse(guestPairUsage, append(slices.Clone(valid), "--free-space")...)
	refuse(guestPairUsage, append([]string{"--root", dir}, valid...)...)
	refuse(guestPairUsage, append([]string{"doctor", "--free-space"}, valid[1:]...)...)
	refuse(guestPairUsage, slices.Insert(slices.Clone(valid), 2, guestPair)...)
	refuse(guestPairUsage, with(1, guestPair+"=private-input")...)
	for _, i := range []int{2, 3, 4, 5, 6, 8} {
		refuse(guestPairUsage, with(i, ".")...)
		refuse(guestPairUsage, with(i, "--secret")...)
	}
	refuse(guestPairUsage, with(7, "bad")...)
	refuse("stackfork: invalid guest trial SHA-256\n", with(7, strings.Repeat("g", 64))...)

	// Each word is valid once and only before the first checkout.
	idle, reopen := slices.Insert(slices.Clone(valid), 2, "idle"), slices.Insert(slices.Clone(valid), 2, "reopen")
	save, verify := slices.Insert(slices.Clone(valid), 2, "save"), slices.Insert(slices.Clone(valid), 2, "verify")
	for word, form := range map[string][]string{"idle": idle, "reopen": reopen, "save": save, "verify": verify} {
		refuse(guestPairUsage, "doctor", guestPair, word)
		refuse(guestPairUsage, form[:9]...)
		refuse(guestPairUsage, append(slices.Clone(form), "private-input")...)
		refuse(guestPairUsage, append(slices.Clone(valid), word)...)
		refuse(guestPairUsage, slices.Insert(slices.Clone(valid), 4, word)...)
		refuse(guestPairUsage, slices.Insert(slices.Clone(valid), 1, word)...)
		refuse(guestPairUsage, slices.Insert(slices.Clone(idle), 2, word)...)
		refuse(guestPairUsage, slices.Insert(slices.Clone(reopen), 2, word)...)
		refuse(guestPairUsage, slices.Insert(slices.Clone(save), 2, word)...)
		refuse(guestPairUsage, slices.Insert(slices.Clone(verify), 2, word)...)
		refuse(guestPairUsage, with(2, word)...)
		badPin := slices.Clone(form)
		badPin[8] = strings.Repeat("g", 64)
		refuse("stackfork: invalid guest trial SHA-256\n", badPin...)
	}
	for _, word := range []string{"--idle", "Idle", "idle=true", "--reopen", "Reopen", "reopen=true", "--save", "Save", "save=true", "saved", "--verify", "Verify", "verify=true", "verified", "warm", "", "serve", "3"} {
		refuse(guestPairUsage, slices.Insert(slices.Clone(valid), 2, word)...)
	}

	// A serve and a warm session need one digit in one place.
	serve, warm := slices.Insert(slices.Clone(valid), 2, "serve", "4"), slices.Insert(slices.Clone(valid), 2, "warm", "4")
	for _, count := range []string{"0", "5", "9", "-1", "+1", "01", "10", " 1", "1 ", "", "one", "1-4", "\u0661", "--visits"} {
		refuse(guestPairUsage, slices.Insert(slices.Clone(valid), 2, "serve", count)...)
		refuse(guestPairUsage, slices.Insert(slices.Clone(valid), 2, "warm", count)...)
	}
	for _, words := range [][]string{
		{"3", "serve"}, {"serve=3"}, {"--serve", "3"}, {"Serve", "3"}, {"serve", "--visits", "3"}, {"serve", "3", "3"},
		{"serve", "3", "reopen"}, {"reopen", "serve", "3"}, {"idle", "serve", "3"}, {"serve", "3", "serve", "3"}, {"reopen", "3"}, {"idle", "3"},
		{"3", "warm"}, {"warm=3"}, {"--warm", "3"}, {"Warm", "3"}, {"warm", "--visits", "3"}, {"warm", "3", "3"}, {"warm", "3", "warm", "3"},
		{"serve", "3", "warm"}, {"serve", "warm", "3"}, {"warm", "serve", "3"}, {"warm", "3", "serve", "3"}, {"reopen", "warm", "3"}, {"warm", "3", "idle"},
		{"save", "3"}, {"3", "save"}, {"serve", "3", "save"}, {"serve", "save"}, {"save", "serve", "3"}, {"warm", "3", "save"}, {"save", "warm", "3"},
		{"verify", "3"}, {"3", "verify"}, {"serve", "3", "verify"}, {"serve", "verify"}, {"verify", "serve", "3"}, {"warm", "3", "verify"}, {"verify", "warm", "3"},
	} {
		refuse(guestPairUsage, slices.Insert(slices.Clone(valid), 2, words...)...)
	}
	refuse(guestPairUsage, "doctor", guestPair, "serve")
	refuse(guestPairUsage, "doctor", guestPair, "serve", "3")
	refuse(guestPairUsage, serve[:10]...)
	refuse(guestPairUsage, append(slices.Clone(serve), "private-input")...)
	refuse(guestPairUsage, append(slices.Clone(valid), "serve", "3")...)
	refuse(guestPairUsage, slices.Insert(slices.Clone(valid), 1, "serve", "3")...)
	refuse(guestPairUsage, "doctor", guestPair, "warm")
	refuse(guestPairUsage, "doctor", guestPair, "warm", "3")
	refuse(guestPairUsage, warm[:10]...)
	refuse(guestPairUsage, append(slices.Clone(warm), "private-input")...)
	refuse(guestPairUsage, append(slices.Clone(valid), "warm", "3")...)
	refuse(guestPairUsage, slices.Insert(slices.Clone(valid), 1, "warm", "3")...)
	for _, form := range [][]string{serve, warm} {
		badPin := slices.Clone(form)
		badPin[9] = strings.Repeat("g", 64)
		refuse("stackfork: invalid guest trial SHA-256\n", badPin...)
	}

	// Every other guest option keeps its own usage error.
	for _, other := range []string{
		"--guest-prepare", "--guest-check", "--guest-probe", "--guest-idle", "--guest-recoverable", "--guest-recover",
		"--guest-handoff", "--guest-checkpoint", guestStatusPrepare, guestStatusCheck, guestStatusCreate, guestStatusRead, guestStatusServe,
	} {
		out, stderr, code := runCLI(t, append(slices.Clone(valid), other)...)
		if code != 1 || out != "" || !strings.HasPrefix(stderr, "stackfork: usage: stackfork doctor "+other+" ") {
			t.Errorf("combined with %s: %d %q %q", other, code, out, stderr)
		}
	}

	want := "stackfork: the guest API trial requires an Apple silicon Mac\n"
	closed, unread, unsure := want, want, want
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		want, closed, unread, unsure = guestPairRefused, guestPairClosed, guestPairUnread, guestPairUnsure
	}
	refuse(want, valid...)
	refuse(want, idle...)
	refuse(want, save...)
	refuse(closed, reopen...)
	refuse(unsure, verify...)
	refuse(unread, serve...)
	refuse(unread, warm...)
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("refusal wrote files: %v %v", entries, err)
	}
}

// Nobody reads this pipe, so the write of the error blocks. The limit is the
// same on every platform.
func TestGuestPairErrorLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, stalled := io.Pipe()
		defer r.Close()
		var out bytes.Buffer
		start := time.Now()
		code := Run([]string{"doctor", guestPair}, &out, stalled)
		if elapsed := time.Since(start); code != 1 || out.Len() != 0 || elapsed != 5*time.Second {
			t.Errorf("stalled stderr: %d %q after %s", code, &out, elapsed)
		}
	})
}

// guestPairSample has two unused preparations and an API bundle with a
// stand-in for the pinned helper.
type guestPairSample struct {
	roots, states             [2]string
	home, inputs, bundle, pin string
	form                      string // the words before the first checkout, if any
}

// newGuestPairSample uses the stand-in of the build status trials if source is
// empty. No client is on PATH once both helpers are built.
func newGuestPairSample(t *testing.T, source string) *guestPairSample {
	t.Helper()
	p := &guestPairSample{}
	p.bundle, p.pin = guestStatusBundle(t)
	// An API bundle has another program in the place of the status one.
	if err := os.Rename(filepath.Join(p.bundle, "status"), filepath.Join(p.bundle, "api")); err != nil {
		t.Fatal(err)
	}
	if source != "" {
		p.useHelper(t, source)
	}
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p.home, p.inputs = filepath.Join(tmp, "home"), filepath.Join(tmp, "inputs")
	p.roots = [2]string{filepath.Join(tmp, "first"), filepath.Join(tmp, "second")}
	for _, dir := range []string{p.home, p.inputs, filepath.Join(p.roots[0], ".git"), filepath.Join(p.roots[1], ".git")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, root := range p.roots {
		writeGuestFile(t, filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"))
		writeGuestFile(t, filepath.Join(root, "compose.yaml"), guestSample(t, "", "compose.yaml"))
	}
	t.Setenv("HOME", p.home)
	t.Setenv("PATH", "")
	p.states[0] = prepareGuestState(t, "--guest-prepare", p.roots[0])
	// Only a busy port is sure to give the second preparation another one.
	held := p.hold(t, 0)
	p.states[1] = prepareGuestState(t, "--guest-prepare", p.roots[1])
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}

// hold listens on one saved port, so it also shows that the port is free.
func (p *guestPairSample) hold(t *testing.T, i int) net.Listener {
	t.Helper()
	held, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", readGuestPort(t, p.roots[i], p.states[i])))
	if err != nil {
		t.Fatal("cannot listen on a saved port", i, err)
	}
	return held
}

func (p *guestPairSample) tree(t *testing.T) string {
	t.Helper()
	return guestTree(t, p.roots[0], p.roots[1], p.states[0], p.states[1], p.home)
}

func (p *guestPairSample) command(ctx context.Context, bundle, pin string) *exec.Cmd {
	args := append([]string{"doctor", guestPair}, strings.Fields(p.form)...)
	args = append(args, p.roots[0], p.states[0], p.roots[1], p.states[1], bundle, pin, p.inputs)
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(os.Environ(), guestStatusProcess+"=1", "STACKFORK_TEST_CANARY=private")
	return cmd
}

// guestPairHelperSource takes both ports and marks the first preparation as
// used, like the real helper. It then prints both URLs and waits for the CLI
// to stop it. It starts no VM.
const guestPairHelperSource = `//go:build enginevm

package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
)

func fail(message string) {
	os.Stderr.WriteString(message)
	os.Exit(1)
}

func main() {
	stop := make(chan os.Signal, 2)
	signal.Notify(stop, os.Interrupt)
	go func() {
		os.NewFile(3, "owner").Read(make([]byte, 1))
		stop <- os.Interrupt
	}()
	// The arguments are pair-owned -boot-inputs DIR ROOT_A STATE_A ROOT_B STATE_B.
	var held []net.Listener
	var claim, urls string
	for i, state := range []string{os.Args[5], os.Args[7]} {
		files, _ := filepath.Glob(filepath.Join(state, "*", "manifest.json"))
		data, _ := os.ReadFile(files[0])
		var saved struct{ Ports []struct{ Host int } }
		json.Unmarshal(data, &saved)
		ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", saved.Ports[0].Host))
		if err != nil {
			fail("guest pair refused\n")
		}
		held = append(held, ln)
		if i == 0 {
			claim = filepath.Join(filepath.Dir(files[0]), "guest-pair")
		}
		urls += fmt.Sprintf("http://%s/%s\n", ln.Addr(), strings.Repeat(fmt.Sprint(i+1), 32))
	}
	if os.Mkdir(claim, 0700) != nil {
		fail("guest pair refused\n")
	}
	os.Stdout.WriteString(urls)
	<-stop
	for _, ln := range held {
		ln.Close()
	}
	fail("guest pair failed, do not use these preparations again\n")
}
`

// useHelper builds another stand-in in the module that guestStatusBundle left
// beside the bundle. It needs the Go command on PATH.
func (p *guestPairSample) useHelper(t *testing.T, source string) {
	t.Helper()
	module, helper := filepath.Join(filepath.Dir(p.bundle), "module"), filepath.Join(p.bundle, "stackfork-guest")
	writeGuestFile(t, filepath.Join(module, "cmd", "stackfork-guest", "main.go"), []byte(source))
	build := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-tags", "enginevm", "-o", helper, "./cmd/stackfork-guest")
	build.Dir = module
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	if err := os.Chmod(helper, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(helper)
	if err != nil {
		t.Fatal(err)
	}
	p.pin = fmt.Sprintf("%x", sha256.Sum256(data))
}

// The CLI must exit although nobody reads a full pipe, which stays open. Only
// a real process can show that no blocked write keeps it alive.
func TestGuestPairStalledOutput(t *testing.T) {
	p := newGuestPairSample(t, guestPairHelperSource)
	claimed := func(t *testing.T) bool {
		t.Helper()
		found, err := filepath.Glob(filepath.Join(p.states[0], "*", "guest-pair"))
		if err != nil {
			t.Fatal(err)
		}
		return len(found) == 1
	}
	// run fills stderr, and stdout too if they are the same pipe.
	run := func(t *testing.T, joined bool) {
		t.Helper()
		r, w, zeros := fullGuestPipe(t, 0)
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		cmd := p.command(ctx, p.bundle, p.pin)
		var stdout bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, w
		if joined {
			cmd.Stdout = w
		}
		err := cmd.Run()
		if ctx.Err() != nil {
			t.Fatal("the CLI did not exit with a full pipe", err)
		}
		if cmd.ProcessState.ExitCode() != 1 || stdout.Len() != 0 {
			t.Errorf("unexpected result: %v, %d bytes of output", err, stdout.Len())
		}
		// The pipe was full to the end, so the limits ended both writes.
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if err := r.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if data, err := io.ReadAll(r); err != nil || len(data) != zeros {
			t.Errorf("the CLI wrote to a full pipe: %d bytes, want %d, %v", len(data), zeros, err)
		}
	}

	t.Run("busy_port", func(t *testing.T) {
		held := p.hold(t, 1)
		defer held.Close()
		before := p.tree(t)
		// The same refusal with a reader, to show what the full pipe loses.
		cmd := p.command(t.Context(), p.bundle, p.pin)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if cmd.ProcessState.ExitCode() != 1 || stdout.Len() != 0 || stderr.String() != guestPairRefused {
			t.Errorf("unexpected result: %v %q %q", err, &stdout, &stderr)
		}
		run(t, false)
		if p.tree(t) != before {
			t.Error("a refused pair changed the files")
		}
	})
	t.Run("joined", func(t *testing.T) {
		if claimed(t) {
			t.Fatal("the preparation was already used")
		}
		run(t, true)
		// The helper claims it just before it prints the URLs. Without a claim
		// only the error would have met the full pipe.
		if !claimed(t) {
			t.Error("the helper did not reach its URLs")
		}
	})
	// The helper held both ports until it exited.
	for i := range p.states {
		if err := p.hold(t, i).Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// guestPairSaveSource claims the first preparation like the real helper and
// prints the result of a save. A file beside the boot inputs has what comes
// before that line. It starts no VM.
const guestPairSaveSource = `//go:build enginevm

package main

import (
	"os"
	"path/filepath"
)

func main() {
	// The arguments are pair-save-owned -boot-inputs DIR ROOT_A STATE_A ROOT_B STATE_B.
	if len(os.Args) != 8 || os.Args[1] != "pair-save-owned" {
		os.Exit(2)
	}
	files, _ := filepath.Glob(filepath.Join(os.Args[5], "*", "manifest.json"))
	if os.Mkdir(filepath.Join(filepath.Dir(files[0]), "guest-pair"), 0700) != nil {
		os.Exit(1)
	}
	before, _ := os.ReadFile(filepath.Join(os.Args[3], "before"))
	os.Stdout.WriteString(string(before) + "both saved values verified before the first visit\n")
}
`

// A save prints one line and never a URL, not even one that the helper prints.
func TestGuestPairSave(t *testing.T) {
	p := newGuestPairSample(t, guestPairSaveSource)
	p.form = "save"
	run := func(code int, stdout, stderr string) {
		t.Helper()
		cmd := p.command(t.Context(), p.bundle, p.pin)
		var out, diagnostics bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diagnostics
		err := cmd.Run()
		if cmd.ProcessState.ExitCode() != code || out.String() != stdout || diagnostics.String() != stderr {
			t.Errorf("unexpected result: %v, %d bytes of output, %q", err, out.Len(), &diagnostics)
		}
	}
	run(0, "both saved values verified before the first visit\n", "")
	used := p.tree(t)
	run(1, "", guestPairRefused)
	if p.tree(t) != used {
		t.Error("a refused save changed the files")
	}
	claims, err := filepath.Glob(filepath.Join(p.states[0], "*", "guest-pair"))
	if err != nil || len(claims) != 1 {
		t.Fatal("expected one claim", len(claims), err)
	}
	if err := os.Remove(claims[0]); err != nil {
		t.Fatal(err)
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/%s\n", readGuestPort(t, p.roots[0], p.states[0]), strings.Repeat("a", 32))
	writeGuestFile(t, filepath.Join(p.inputs, "before"), []byte(url))
	run(1, "", guestPairFailed)
}

// The stand-in knows no pair command, like an older helper. The CLI must pass
// it only the fixed arguments and leave both preparations unused.
func TestGuestPairOlderHelper(t *testing.T) {
	p := newGuestPairSample(t, "")
	bundle, pin, inputs := p.bundle, p.pin, p.inputs
	tree := p.tree(t)
	seen := filepath.Join(inputs, "seen")
	want := guestPairRefused
	run := func(bundle, pin string) {
		t.Helper()
		cmd := p.command(t.Context(), bundle, pin)
		var stdout, stderr bytes.Buffer
		cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader("private-input"), &stdout, &stderr
		err := cmd.Run()
		if cmd.ProcessState.ExitCode() != 1 || stdout.Len() != 0 || stderr.String() != want {
			t.Errorf("unexpected result: %v %q %q", err, &stdout, &stderr)
		}
		if p.tree(t) != tree {
			t.Error("a refused pair changed the files")
		}
	}

	run(bundle, fmt.Sprintf("%064x", 1))
	if _, err := os.Lstat(seen); !os.IsNotExist(err) {
		t.Fatal("started a helper with another digest", err)
	}
	// Each trial has its own command, which an older helper does not know.
	for form, verb := range map[string]string{"": "pair-owned", "idle": "pair-idle-owned", "save": "pair-save-owned"} {
		p.form = form
		run(bundle, pin)
		data, err := os.ReadFile(seen)
		if err != nil {
			t.Fatal("the helper did not start", err)
		}
		var call struct {
			Args, Env        []string
			Input, Dir, Mode string
		}
		if err := json.Unmarshal(data, &call); err != nil {
			t.Fatal(err)
		}
		want := []string{verb, "-boot-inputs", inputs, p.roots[0], p.states[0], p.roots[1], p.states[1]}
		if !slices.Equal(call.Args, want) || len(call.Env) != 0 || call.Input != "" {
			t.Errorf("helper input: %q %d %q", call.Args, len(call.Env), call.Input)
		}
		if filepath.Dir(call.Dir) != "/private/tmp" || !strings.HasPrefix(filepath.Base(call.Dir), "sf-pair-") || call.Mode != "drwx------" {
			t.Errorf("helper ran in %s with mode %s", call.Dir, call.Mode)
		} else if _, err := os.Lstat(call.Dir); !os.IsNotExist(err) {
			t.Error("kept the private helper copy", err)
		}
		if err := os.Remove(seen); err != nil {
			t.Fatal(err)
		}
	}

	// Two unused preparations have nothing to read. The CLI sees that without a
	// helper and never starts a trial in its place.
	for form, message := range map[string]string{"reopen": guestPairClosed, "verify": guestPairUnsure, "serve 2": guestPairUnread, "warm 2": guestPairUnread} {
		p.form, want = form, message
		run(bundle, pin)
		if _, err := os.Lstat(seen); !os.IsNotExist(err) {
			t.Fatal("started a helper without a finished pair", err)
		}
	}
	p.form, want = "", guestPairRefused

	// A status bundle has no API program, whatever its digest is.
	if err := os.Rename(filepath.Join(bundle, "api"), filepath.Join(bundle, "status")); err != nil {
		t.Fatal(err)
	}
	run(bundle, pin)
	if _, err := os.Lstat(seen); !os.IsNotExist(err) {
		t.Fatal("started a status helper", err)
	}
}
