package apple

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Shell steps in place of the real helper. Every script has endpoint, its last
// argument, and seen set and starts in the private copy. The parent requires a real socket, so nc
// binds one. The script waits for the parent before it removes anything.
const (
	jobScriptBind = `socket="$endpoint/docker.sock"
/usr/bin/nc -lU "$socket" </dev/null >/dev/null 2>&1 3<&- 4<&- & peer=$!
trap 'kill $peer; exit 1' INT
while [ ! -S "$socket" ]; do /bin/sleep 0.01; done
/bin/chmod 600 "$socket"
`
	jobScriptRecord = `/bin/mkdir -m 700 boot && printf key >boot/initrd
{ /usr/bin/stat -f '%d %i docker.sock' "$socket"; /usr/bin/stat -f '%d %i .' boot
/usr/bin/stat -f '%d %i initrd' boot/initrd; echo; } >&4
`
	jobScriptURL   = `printf 'unix://%s\n' "$socket"` + "\n"
	jobScriptAwait = `read -r go <&4 && [ "$go" = go ] || { kill $peer; exit 8; }
printf x >"$seen/admitted"
`
	jobScriptOpen  = jobScriptBind + jobScriptRecord + jobScriptURL + jobScriptAwait
	jobScriptStop  = `kill $peer; wait $peer 2>/dev/null`
	jobScriptClose = jobScriptStop + `; /bin/rm -f "$socket"; /bin/rmdir "$endpoint"; /bin/rm -r boot`
	jobScriptDone  = `printf 'guest job delivered\n'`
)

// jobCall runs the parent with a shell script in place of the helper.
type jobCall struct {
	jobCommand
	ctx                  context.Context
	bundle, boot         string
	seen, staged, script string
	sink                 *commandSink
}

func newJobCall(t *testing.T, script string) *jobCall {
	t.Helper()
	t.Setenv("STACKFORK_TEST_CANARY", "private")
	dir := physicalJobDir(t)
	c := &jobCall{
		ctx: t.Context(), script: script, bundle: filepath.Join(dir, "bundle"), boot: filepath.Join(dir, "boot"),
		seen: filepath.Join(dir, "seen"), sink: &commandSink{lines: make(chan string, 4)},
	}
	if err := os.Mkdir(c.seen, 0700); err != nil {
		t.Fatal("cannot create the test directory")
	}
	c.jobCommand = jobCommand{prepare: 30 * time.Second, limit: time.Minute, stop: 5 * time.Second, print: time.Minute, stage: func(_ context.Context, _ string, files *jobDir, _ [32]byte) error {
		c.staged = files.dir
		// Append, so that a second call would show.
		header := fmt.Sprintf("#!/bin/sh\nseen='%s'\nfor endpoint; do :; done\n", c.seen) +
			"printf '%s\\n' \"$@\" >>\"$seen/args\"\n" +
			"[ -z \"${STACKFORK_TEST_CANARY+set}\" ] && [ -p /dev/fd/3 ] && [ -S /dev/fd/4 ] || exit 9\n"
		text := func(body string) func(io.Writer) error {
			return func(w io.Writer) error { _, err := io.WriteString(w, body); return err }
		}
		return errors.Join(files.write(probeCommand, 0500, text(header+c.script+"\n")), files.write("init", 0600, text("init")))
	}}
	t.Cleanup(func() {
		if c.staged != "" {
			os.RemoveAll(c.staged)
		}
	})
	return c
}

func (c *jobCall) call() error { return c.run(c.ctx, c.bundle, [32]byte{}, c.boot, c.sink) }

// jobOutcome names the public parts of an error. The rest can have a path.
func jobOutcome(err error) string {
	var parts []string
	for _, known := range []error{ErrJobRefused, ErrJobUnused, ErrJobUnconfirmed, ErrJobCleanup, ErrJobLeftover} {
		if errors.Is(err, known) {
			parts = append(parts, known.Error())
		}
	}
	if err != nil && parts == nil {
		return "unknown error"
	}
	return strings.Join(parts, ", ")
}

func (c *jobCall) expect(t *testing.T, want ...error) {
	t.Helper()
	if got := jobOutcome(c.call()); got != jobOutcome(errors.Join(want...)) {
		t.Errorf("got %q, want %q", got, jobOutcome(errors.Join(want...)))
	}
}

func (c *jobCall) saw(name string) bool {
	_, err := os.Lstat(filepath.Join(c.seen, name))
	return err == nil
}

// checkRan requires one start of the helper and returns its endpoint directory.
func (c *jobCall) checkRan(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(c.seen, "args"))
	if err != nil {
		t.Fatal("the helper did not run")
	}
	args := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	want := []string{"serve-job-owned", "-boot-inputs", c.boot}
	if c.hello {
		want = []string{"serve-hello-owned", "-boot-inputs", c.boot, "-blobs", c.blobs}
	}
	last := len(args) - 1
	if !slices.Equal(args[:last], want) || filepath.Dir(args[last]) != "/private/tmp" {
		t.Fatal("unexpected helper arguments", len(args))
	}
	t.Cleanup(func() { os.RemoveAll(args[last]) })
	return args[last]
}

// checkCalled also requires that the private copy is gone.
func (c *jobCall) checkCalled(t *testing.T) string {
	t.Helper()
	dir := c.checkRan(t)
	if _, err := os.Lstat(c.staged); !os.IsNotExist(err) {
		t.Error("kept the private copy")
	}
	return dir
}

func (c *jobCall) checkEndpointGone(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Error("kept the endpoint")
	}
}

func checkKept(t *testing.T, path string) {
	t.Helper()
	if data, err := os.ReadFile(path); err != nil || string(data) != "kept" {
		t.Error("deleted or changed a replacement")
	}
}

func TestJobCommand(t *testing.T) {
	const good = jobScriptOpen + jobScriptClose + "\n" + jobScriptDone
	for _, tc := range []struct {
		name, script string
		want         error
		published    bool
	}{
		{"delivered", good, nil, true},
		{"no_result", jobScriptOpen + jobScriptClose, ErrJobUnconfirmed, true},
		{"failed", good + "; exit 1", ErrJobUnconfirmed, true},
		{"refused_after_url", jobScriptOpen + jobScriptClose + `; printf 'guest job not served\n' >&2; exit 1`, ErrJobUnconfirmed, true},
		{"unused", jobScriptOpen + jobScriptClose + `; printf 'guest job unused\n' >&2; exit 1`, ErrJobUnused, true},
		{"unused_with_result", good + `; printf 'guest job unused\n' >&2; exit 1`, ErrJobUnconfirmed, true},
		{"unused_without_failure", jobScriptOpen + jobScriptClose + `; printf 'guest job unused\n' >&2`, ErrJobUnconfirmed, true},
		{"extra_output", good + "; printf x", ErrJobUnconfirmed, true},
		{"long_output", good + "; /usr/bin/head -c 4194304 /dev/zero", ErrJobUnconfirmed, true},
		{"diagnostics", good + "; printf x >&2", ErrJobUnconfirmed, true},
		// The parent removes the socket and the boot files of a killed helper.
		{"killed", jobScriptOpen + jobScriptStop + "; kill -KILL $$", ErrJobUnconfirmed, true},
		{"killed_after_result", jobScriptOpen + jobScriptStop + "; " + jobScriptDone + "; kill -KILL $$", ErrJobUnconfirmed, true},
		{"result_only", jobScriptDone, ErrJobRefused, false},
		{"no_socket", `printf 'unix://%s/docker.sock\n' "$endpoint"; ` + jobScriptDone, ErrJobRefused, false},
		{"other_socket", `printf 'unix:///var/run/docker.sock\n'; ` + jobScriptDone, ErrJobRefused, false},
		{"silent", "", ErrJobRefused, false},
		{"refused", `printf 'guest job not served\n' >&2; exit 1`, ErrJobRefused, false},
		{"older_helper", `printf 'usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR\n' >&2; exit 2`, ErrJobRefused, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newJobCall(t, tc.script)
			c.expect(t, tc.want)
			dir := c.checkCalled(t)
			c.checkEndpointGone(t, dir)
			if (len(c.sink.lines) == 1) != tc.published || tc.published && <-c.sink.lines != "unix://"+dir+"/docker.sock\n" {
				t.Fatal("unexpected publication", len(c.sink.lines))
			}
			if c.saw("admitted") != tc.published {
				t.Error("the helper could admit a client without a publication")
			}
		})
	}
}

// The hello-world call differs only in what it asks the helper for. A path that
// the helper could read in another way never reaches it.
func TestHelloCommand(t *testing.T) {
	call := func(t *testing.T, script string) *jobCall {
		t.Helper()
		c := newJobCall(t, script)
		c.hello, c.blobs = true, filepath.Join(filepath.Dir(c.bundle), "blobs")
		return c
	}
	t.Run("delivered", func(t *testing.T) {
		c := call(t, jobScriptOpen+jobScriptClose+"\n"+jobScriptDone)
		c.expect(t)
		dir := c.checkCalled(t)
		c.checkEndpointGone(t, dir)
		if len(c.sink.lines) != 1 || <-c.sink.lines != "unix://"+dir+"/docker.sock\n" {
			t.Error("unexpected publication")
		}
	})
	t.Run("older_helper", func(t *testing.T) {
		c := call(t, `printf 'usage: stackfork-guest serve-job-owned -boot-inputs DIR ENDPOINT_DIR\n' >&2; exit 2`)
		c.expect(t, ErrJobRefused)
		c.checkEndpointGone(t, c.checkCalled(t))
	})
	for name, blobs := range map[string]string{"no_blobs": "", "relative_blobs": "blobs", "unclean_blobs": "/private/tmp/../blobs", "option_blobs": "-boot-inputs"} {
		t.Run(name, func(t *testing.T) {
			c := call(t, "")
			c.blobs = blobs
			c.expect(t, ErrJobRefused)
			if c.saw("args") || c.staged != "" || len(c.sink.lines) != 0 {
				t.Error("used an invalid path")
			}
		})
	}
}

// A replacement stays where it is, and the call never reports a clean end.
func TestJobCommandReplaced(t *testing.T) {
	const replace = jobScriptOpen + jobScriptStop + `; /bin/rm "$socket"; printf kept >"$socket"; `
	for _, tc := range []struct {
		name, script string
		want         []error
	}{
		{"delivered", replace + jobScriptDone, []error{ErrJobCleanup}},
		{"failed", replace + "exit 1", []error{ErrJobUnconfirmed, ErrJobLeftover}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newJobCall(t, tc.script)
			c.expect(t, tc.want...)
			checkKept(t, filepath.Join(c.checkCalled(t), "docker.sock"))
		})
	}
}

// Another directory or file in place of a private one stays, and the call
// reports it. The files of the call itself still go away, also from a directory
// that has moved.
func TestJobCommandIdentity(t *testing.T) {
	for _, tc := range []struct{ name, change, kept string }{
		{"copy", `dir=$(/bin/pwd -P); /bin/mv "$dir" "$seen/moved"; /bin/mkdir -m 700 "$dir"; printf kept >"$dir/marker"`, "marker"},
		{"copy_file", `/bin/rm init; printf kept >init`, "init"},
		{"copy_extra", `printf kept >extra`, "extra"},
		{"boot", `/bin/mv boot "$seen/moved"; /bin/mkdir -m 700 boot; printf kept >boot/marker`, "boot/marker"},
		{"boot_file", `/bin/rm boot/initrd; printf kept >boot/initrd`, "boot/initrd"},
		{"boot_extra", `printf kept >boot/extra`, "boot/extra"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newJobCall(t, jobScriptOpen+tc.change+"; "+jobScriptStop+"; exit 1")
			c.expect(t, ErrJobUnconfirmed, ErrJobLeftover)
			c.checkEndpointGone(t, c.checkRan(t))
			checkKept(t, filepath.Join(c.staged, tc.kept))
			for _, own := range []string{"initrd", "boot/initrd", probeCommand} {
				if c.saw("moved/" + own) {
					t.Error("left a private file in the moved directory")
				}
			}
		})
	}
	t.Run("moved_file", func(t *testing.T) {
		c := newJobCall(t, jobScriptOpen+`/bin/mv boot/initrd "$seen/initrd"; `+jobScriptStop+"; exit 1")
		c.expect(t, ErrJobUnconfirmed, ErrJobLeftover)
		c.checkEndpointGone(t, c.checkCalled(t))
	})
	t.Run("delivered", func(t *testing.T) {
		c := newJobCall(t, jobScriptOpen+jobScriptClose+"; printf kept >extra; "+jobScriptDone)
		c.expect(t, ErrJobCleanup)
		c.checkEndpointGone(t, c.checkRan(t))
		checkKept(t, filepath.Join(c.staged, "extra"))
	})
	// These change the checked copy before the start.
	for _, tc := range []struct {
		name   string
		change func(files *jobDir, script []byte) error
	}{
		{"executable", func(files *jobDir, script []byte) error {
			path := filepath.Join(files.dir, probeCommand)
			return errors.Join(os.Remove(path), os.WriteFile(path, script, 0500))
		}},
		{"executable_content", func(files *jobDir, script []byte) error {
			path := filepath.Join(files.dir, probeCommand)
			return errors.Join(os.Chmod(path, 0700), os.WriteFile(path, script, 0700))
		}},
		{"copy_before_start", func(files *jobDir, script []byte) error {
			return errors.Join(os.Rename(files.dir, filepath.Join(filepath.Dir(files.dir), filepath.Base(files.dir)+"-moved")), os.Mkdir(files.dir, 0700),
				os.WriteFile(filepath.Join(files.dir, probeCommand), script, 0500))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newJobCall(t, `printf x >"$seen/swapped"`)
			stage := c.stage
			c.stage = func(ctx context.Context, bundle string, files *jobDir, pin [32]byte) error {
				t.Cleanup(func() { os.RemoveAll(files.dir + "-moved") })
				return errors.Join(stage(ctx, bundle, files, pin), tc.change(files, []byte("#!/bin/sh\nprintf x >'"+c.seen+"/swapped'\n")))
			}
			if got := jobOutcome(c.call()); !strings.HasPrefix(got, ErrJobRefused.Error()) {
				t.Errorf("got %q", got)
			}
			if c.saw("swapped") || c.saw("args") {
				t.Error("started a changed private copy")
			}
			if _, err := os.Lstat(filepath.Join(c.staged, probeCommand)); (err == nil) != (tc.name != "executable_content") {
				t.Error("unexpected files after the refusal")
			}
		})
	}
}

// No case here may publish a URL, and the helper never admits a client.
func TestJobCommandHandoff(t *testing.T) {
	const announce = jobScriptURL + jobScriptAwait
	const again = jobScriptStop + `; /bin/rm "$socket"` + "\n" + jobScriptBind
	run := func(t *testing.T, script string, want ...error) (*jobCall, string) {
		t.Helper()
		c := newJobCall(t, script)
		c.expect(t, append(want, ErrJobRefused)...)
		if len(c.sink.lines) != 0 {
			t.Error("published an endpoint without a handoff")
		}
		if c.saw("admitted") {
			t.Error("claimed that no guest started after an admission")
		}
		return c, c.checkRan(t)
	}
	t.Run("replaced_socket", func(t *testing.T) {
		c, dir := run(t, jobScriptBind+jobScriptRecord+again+announce, ErrJobLeftover)
		if info, err := os.Lstat(filepath.Join(dir, "docker.sock")); err != nil || info.Mode().Type() != os.ModeSocket {
			t.Error("deleted the other socket")
		}
		c.checkCalled(t)
	})
	t.Run("replaced_endpoint", func(t *testing.T) {
		c, dir := run(t, jobScriptBind+jobScriptRecord+`/bin/mv "$endpoint" "$seen/endpoint"; /bin/mkdir -m 700 "$endpoint"; printf kept >"$endpoint/marker"`+"\n"+announce, ErrJobLeftover)
		checkKept(t, filepath.Join(dir, "marker"))
		c.checkCalled(t)
	})
	t.Run("replaced_boot", func(t *testing.T) {
		c, dir := run(t, jobScriptBind+jobScriptRecord+`/bin/mv boot "$seen/boot"; /bin/mkdir -m 700 boot; printf kept >boot/marker`+"\n"+announce, ErrJobLeftover)
		checkKept(t, filepath.Join(c.staged, "boot/marker"))
		c.checkEndpointGone(t, dir)
	})
	t.Run("replaced_boot_file", func(t *testing.T) {
		c, dir := run(t, jobScriptBind+jobScriptRecord+`/bin/rm boot/initrd; printf kept >boot/initrd`+"\n"+announce, ErrJobLeftover)
		checkKept(t, filepath.Join(c.staged, "boot/initrd"))
		c.checkEndpointGone(t, dir)
	})
	t.Run("replaced_copy_file", func(t *testing.T) {
		c, dir := run(t, jobScriptBind+jobScriptRecord+`/bin/rm init; printf kept >init`+"\n"+announce, ErrJobLeftover)
		checkKept(t, filepath.Join(c.staged, "init"))
		c.checkEndpointGone(t, dir)
	})
	t.Run("lost_socket", func(t *testing.T) {
		c, dir := run(t, jobScriptBind+jobScriptRecord+jobScriptClose+"\n"+announce)
		c.checkCalled(t)
		c.checkEndpointGone(t, dir)
	})
	// Only the helper knew these files, so the parent can't tell whose they are.
	t.Run("killed_before", func(t *testing.T) {
		c, dir := run(t, jobScriptBind+`/bin/mkdir -m 700 boot; printf key >boot/initrd; `+jobScriptStop+"; kill -KILL $$", ErrJobLeftover)
		for _, path := range []string{filepath.Join(dir, "docker.sock"), filepath.Join(c.staged, "boot/initrd")} {
			if _, err := os.Lstat(path); err != nil {
				t.Error("deleted a file of unknown origin")
			}
		}
	})
	t.Run("bad_record", func(t *testing.T) {
		c, dir := run(t, `printf 'x\n\n' >&4; printf 'unix://%s/docker.sock\n' "$endpoint"; exec /bin/sleep 30`)
		c.checkCalled(t)
		c.checkEndpointGone(t, dir)
	})
}

func TestJobRecord(t *testing.T) {
	want := jobRecord{socket: fileID{1, 2}, boot: fileID{1, 3}, files: []jobFile{{name: "application", id: fileID{1, 4}}, {name: "application/x", id: fileID{1, 1 << 63}}}}
	var text strings.Builder
	if err := writeJobRecord(&text, want); err != nil {
		t.Fatal(err)
	}
	valid := text.String()
	got, err := readJobRecord(strings.NewReader(valid))
	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatal("the record changed", err)
	}
	for name, text := range map[string]string{
		"empty": "", "no files": "\n", "no boot": "1 2 docker.sock\n\n", "no end": strings.TrimSuffix(valid, "\n"), "cut": valid[:len(valid)-3],
		"other socket": "1 2 other.sock\n1 3 .\n\n", "other order": "1 3 .\n1 2 docker.sock\n\n",
		"repeated file": "1 2 docker.sock\n1 3 .\n1 4 x\n1 5 x\n\n", "repeated boot": "1 2 docker.sock\n1 3 .\n1 4 .\n\n",
		"parent": "1 2 docker.sock\n1 3 .\n1 4 ../x\n\n", "absolute": "1 2 docker.sock\n1 3 .\n1 4 /x\n\n", "unclean": "1 2 docker.sock\n1 3 .\n1 4 x/\n\n",
		"number": "1 -2 docker.sock\n1 3 .\n\n", "device": "4294967296 2 docker.sock\n1 3 .\n\n", "space": "1 2 docker.sock\n1 3 .\n1 4 x y\n\n",
		"long": "1 2 docker.sock\n1 3 .\n1 4 " + strings.Repeat("x", jobRecordLimit) + "\n\n",
	} {
		if _, err := readJobRecord(strings.NewReader(text)); err != errJobHandoff {
			t.Error("accepted a record with", name)
		}
	}
	for _, reply := range []string{"", "g", "go", "no\n", "\ngo"} {
		if awaitAdmission(strings.NewReader(reply)) != errJobHandoff {
			t.Error("accepted another reply", len(reply))
		}
	}
	if awaitAdmission(strings.NewReader("go\n")) != nil {
		t.Error("refused the admission")
	}
}

func TestJobCommandStopped(t *testing.T) {
	const wait = jobScriptOpen + `trap '` + jobScriptClose + `; exit 1' INT; while :; do /bin/sleep 0.05; done`
	t.Run("canceled", func(t *testing.T) {
		c := newJobCall(t, wait)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.ctx = ctx
		// Cancel after the admission. The script then has its own trap.
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			for ; ctx.Err() == nil; time.Sleep(10 * time.Millisecond) {
				if c.saw("admitted") {
					time.Sleep(50 * time.Millisecond)
					cancel()
				}
			}
		}()
		c.expect(t, ErrJobUnconfirmed)
		cancel()
		<-stopped
		c.checkEndpointGone(t, c.checkCalled(t))
	})
	t.Run("deadline", func(t *testing.T) {
		c := newJobCall(t, wait)
		c.limit = 2 * time.Second
		c.expect(t, ErrJobUnconfirmed)
		c.checkEndpointGone(t, c.checkCalled(t))
	})
	// The parent admits nobody after a failed publication. The script ends with
	// its default trap, and the parent removes what it recorded.
	for name, change := range map[string]func(c *jobCall, cancel func()) (undo func()){
		"canceled_output": func(c *jobCall, cancel func()) func() {
			release := make(chan struct{})
			c.sink.after = func(n int) (int, error) { cancel(); <-release; return n, nil }
			return func() { close(release) }
		},
		"lost_output": func(c *jobCall, _ func()) func() {
			c.sink.after = func(int) (int, error) { return 0, errors.New("no reader") }
			return func() {}
		},
		"blocked_output": func(c *jobCall, _ func()) func() {
			c.print = 50 * time.Millisecond
			release := make(chan struct{})
			c.sink.after = func(n int) (int, error) { <-release; return n, nil }
			return func() { close(release) }
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newJobCall(t, wait)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c.ctx = ctx
			undo := change(c, cancel)
			c.expect(t, ErrJobUnconfirmed)
			undo()
			c.checkEndpointGone(t, c.checkCalled(t))
			if c.saw("admitted") {
				t.Error("admitted a client without a publication")
			}
		})
	}
	t.Run("ignored_interrupt", func(t *testing.T) {
		c := newJobCall(t, jobScriptOpen+jobScriptStop+`; trap '' INT; while :; do /bin/sleep 0.05; done`)
		c.limit, c.stop = 2*time.Second, 200*time.Millisecond
		c.expect(t, ErrJobUnconfirmed)
		c.checkEndpointGone(t, c.checkCalled(t))
	})
}

// One limit covers the copies and the helper's preparation. Only the source
// can stall here, as on a lost volume.
func TestJobCommandBudget(t *testing.T) {
	// stall makes the stage read a source that never answers. It returns the
	// two ends, and closes entered once the copy waits for data.
	stall := func(t *testing.T, c *jobCall) (entered chan struct{}, finish func()) {
		t.Helper()
		entered = make(chan struct{})
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal("cannot create a pipe")
		}
		read := make(chan struct{})
		c.stage = func(ctx context.Context, _ string, files *jobDir, _ [32]byte) error {
			c.staged = files.dir
			return files.write(probeCommand, 0500, func(dst io.Writer) error {
				return copySource(ctx, func() (*os.File, int64, error) {
					defer close(read)
					close(entered)
					// No deadline or cancellation ends this read.
					if _, err := r.Read(make([]byte, 1)); err != nil {
						return nil, 0, err
					}
					return r, 1, nil
				}, dst)
			})
		}
		return entered, func() {
			// The abandoned reader still finishes, and writes nowhere.
			io.WriteString(w, "late")
			w.Close()
			<-read
			if _, err := os.Lstat(c.staged); !os.IsNotExist(err) {
				t.Error("a late read brought the private copy back")
			}
		}
	}
	quick := func(t *testing.T, c *jobCall) {
		t.Helper()
		began := time.Now()
		c.expect(t, ErrJobRefused)
		if took := time.Since(began); took > 5*time.Second {
			t.Error("the preparation outlived its limit for", took)
		}
		if c.saw("args") || len(c.sink.lines) != 0 {
			t.Error("started the helper")
		}
		if _, err := os.Lstat(c.staged); c.staged != "" && !os.IsNotExist(err) {
			t.Error("kept the private copy")
		}
	}
	t.Run("canceled_before", func(t *testing.T) {
		c := newJobCall(t, "")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		c.ctx = ctx
		quick(t, c)
		if c.staged != "" {
			t.Error("staged files for a canceled call")
		}
	})
	t.Run("canceled_stage", func(t *testing.T) {
		c := newJobCall(t, "")
		entered, finish := stall(t, c)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c.ctx = ctx
		go func() { <-entered; cancel() }()
		quick(t, c)
		finish()
	})
	t.Run("stage_deadline", func(t *testing.T) {
		c := newJobCall(t, "")
		_, finish := stall(t, c)
		c.prepare = 100 * time.Millisecond
		quick(t, c)
		finish()
	})
	// The same limit continues in the helper.
	for name, script := range map[string]string{
		"helper_deadline":  `trap 'exit 1' INT; while :; do /bin/sleep 0.05; done`,
		"handoff_deadline": `trap 'exit 1' INT; printf 'unix://%s/docker.sock\n' "$endpoint"; while :; do /bin/sleep 0.05; done`,
	} {
		t.Run(name, func(t *testing.T) {
			c := newJobCall(t, script)
			c.prepare = 500 * time.Millisecond
			began := time.Now()
			c.expect(t, ErrJobRefused)
			if took := time.Since(began); took > 5*time.Second {
				t.Error("the preparation outlived its limit for", took)
			}
			c.checkEndpointGone(t, c.checkCalled(t))
			if len(c.sink.lines) != 0 {
				t.Error("published an endpoint after the limit")
			}
		})
	}
	// The limit of the preparation doesn't apply to the client.
	t.Run("ended_preparation", func(t *testing.T) {
		c := newJobCall(t, jobScriptOpen+"/bin/sleep 2.5; "+jobScriptClose+"; "+jobScriptDone)
		c.prepare = 2 * time.Second
		c.expect(t)
		c.checkEndpointGone(t, c.checkCalled(t))
	})
}

// None of these may start the helper.
func TestJobCommandRefusals(t *testing.T) {
	refuse := func(name string, change func(c *jobCall)) {
		t.Run(name, func(t *testing.T) {
			c := newJobCall(t, "")
			change(c)
			c.expect(t, ErrJobRefused)
			if c.saw("args") || len(c.sink.lines) != 0 {
				t.Fatal("started the helper")
			}
			if c.staged != "" {
				if _, err := os.Lstat(c.staged); !os.IsNotExist(err) {
					t.Fatal("kept the private copy")
				}
			}
		})
	}
	refuse("relative_bundle", func(c *jobCall) { c.bundle = "bundle" })
	refuse("unclean_bundle", func(c *jobCall) { c.bundle += "/." })
	refuse("relative_inputs", func(c *jobCall) { c.boot = "boot" })
	refuse("unclean_inputs", func(c *jobCall) { c.boot += "/" })
	refuse("missing_bundle", func(c *jobCall) { c.stage = stageJob })
	refuse("canceled", func(c *jobCall) {
		ctx, cancel := context.WithCancel(c.ctx)
		cancel()
		c.ctx = ctx
	})
	refuse("failed_stage", func(c *jobCall) {
		c.stage = func(_ context.Context, _ string, files *jobDir, _ [32]byte) error {
			c.staged = files.dir
			return errProbeBundle
		}
	})
}
