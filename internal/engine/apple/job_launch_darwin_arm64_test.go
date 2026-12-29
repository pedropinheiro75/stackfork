//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

const (
	jobHelperUsage = "usage: stackfork-guest serve-job-owned -boot-inputs DIR ENDPOINT_DIR\n" +
		"       stackfork-guest serve-hello-owned -boot-inputs DIR -blobs DIR ENDPOINT_DIR\n" +
		"       stackfork-guest check-job-inputs [-boot-inputs DIR]\n"
	jobHelperRefused = "guest job not served\n"
)

// buildJobBundle runs the trusted build script. The child gets no output pipe
// of its own, so a failure reports only the exit status.
func buildJobBundle(t *testing.T, env []string) string {
	t.Helper()
	bundle := filepath.Join(physicalTemp(t), "bundle")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	build := func(args ...string) error {
		cmd := exec.CommandContext(ctx, "../../../scripts/build-guest-trial.sh", args...)
		cmd.Env = env
		return cmd.Run()
	}
	for _, args := range [][]string{{"--job"}, {"--job", "bundle"}, {"--job", bundle, "/usr/bin/true"}, {"--job", "--status", bundle}} {
		if build(args...) == nil {
			t.Fatal("the build accepted other arguments", len(args))
		}
	}
	if _, err := os.Lstat(bundle); !os.IsNotExist(err) {
		t.Fatal("a refused build left files")
	}
	if err := build("--job", bundle); err != nil {
		t.Fatal("cannot build the job bundle", err)
	}
	if build("--job", bundle) == nil {
		t.Fatal("overwrote an existing build")
	}
	if !holdsNames(bundle, "init", "job", "launcher", "stackfork-guest") {
		t.Fatal("unexpected files in the job bundle")
	}
	return bundle
}

// copyJobFiles copies the named files to a new private directory.
func copyJobFiles(t *testing.T, source string, names ...string) string {
	t.Helper()
	dir := physicalTemp(t)
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(source, name))
		if err != nil {
			t.Fatal("missing a job file")
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0700); err != nil {
			t.Fatal("cannot copy a job file")
		}
	}
	return dir
}

func jobKernelNames() (names []string) {
	for name := range kernelFiles(false) {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func jobPair(t *testing.T) (net.Conn, *os.File) {
	t.Helper()
	own, peer, err := jobSocket()
	if err != nil {
		t.Fatal("cannot create the handoff")
	}
	t.Cleanup(func() {
		own.Close()
		peer.Close()
	})
	return own, peer
}

// jobHelper is one real helper after its record, with this test as its caller.
type jobHelper struct {
	*jobEndpoint
	cmd     *exec.Cmd
	stderr  bytes.Buffer
	own     *os.File // Closing it loses the owner.
	out     *os.File
	handoff net.Conn
	copy    *jobDir
	packed  *jobDir
}

func startJobHelper(t *testing.T, bundle, kernel string) *jobHelper {
	t.Helper()
	h := &jobHelper{jobEndpoint: newEndpoint(t)}
	lifetime, own := servePipe(t)
	out, w := servePipe(t)
	handoff, peer := jobPair(t)
	h.own, h.out, h.handoff = own, out, handoff
	h.cmd = exec.CommandContext(t.Context(), filepath.Join(bundle, "stackfork-guest"), "serve-job-owned", "-boot-inputs", kernel, h.dir)
	h.cmd.Dir, h.cmd.Env, h.cmd.Stdout, h.cmd.Stderr = "/", []string{}, w, &h.stderr
	h.cmd.ExtraFiles = []*os.File{lifetime, peer}
	if h.cmd.Start() != nil || w.Close() != nil || peer.Close() != nil {
		t.Fatal("cannot start the helper")
	}
	t.Cleanup(func() {
		if h.cmd.ProcessState == nil {
			h.cmd.Process.Kill()
			h.cmd.Wait()
		}
	})
	limit := time.Now().Add(30 * time.Second)
	if out.SetReadDeadline(limit) != nil || handoff.SetDeadline(limit) != nil {
		t.Fatal("cannot limit the wait for the endpoint")
	}
	record, err := readJobRecord(handoff)
	if err != nil {
		t.Fatal("the helper sent no record")
	}
	line := make([]byte, len(h.line()))
	if _, err := io.ReadFull(out, line); err != nil || string(line) != h.line() || h.take(record.socket) != nil {
		t.Fatal("the helper published no endpoint", len(line))
	}
	if h.copy, err = openJobDir(bundle); err != nil {
		t.Fatal("the bundle is not private")
	}
	t.Cleanup(h.copy.close)
	if h.packed, err = h.copy.adopt(record); err != nil {
		t.Fatal("the record doesn't match the boot files")
	}
	t.Cleanup(h.packed.close)
	// The files were complete before that line. No key has a file of its own.
	if !holdsNames(h.packed.dir, "Image", "application", "blobs", "initrd", "launcher") || len(h.packed.files) != 11 {
		t.Error("unexpected boot files", len(h.packed.files))
	}
	return h
}

func (h *jobHelper) admit(t *testing.T) {
	t.Helper()
	if _, err := io.WriteString(h.handoff, jobAdmit); err != nil {
		t.Fatal("cannot admit a client")
	}
}

func (h *jobHelper) failed(t *testing.T) {
	t.Helper()
	h.cmd.Wait()
	if h.cmd.ProcessState.ExitCode() != 1 || h.stderr.String() != jobHelperRefused {
		t.Error("unexpected end", h.cmd.ProcessState.ExitCode(), h.stderr.Len())
	}
	checkRest(t, h.out, "")
	h.checkGone(t)
}

// ping reports whether the endpoint answers within the limit.
func (h *jobHelper) ping(t *testing.T, limit time.Duration) bool {
	t.Helper()
	conn, err := net.Dial("unix", h.path())
	if err != nil {
		t.Fatal("cannot reach the endpoint")
	}
	defer conn.Close()
	io.WriteString(conn, "GET /_ping HTTP/1.1\r\nHost: docker\r\n\r\n")
	if conn.SetReadDeadline(time.Now().Add(limit)) != nil {
		t.Fatal("cannot limit the read")
	}
	n, _ := conn.Read(make([]byte, 1))
	return n != 0
}

// TestJobHelper uses the real helper and its checks, but no client, so no
// guest starts.
func TestJobHelper(t *testing.T) {
	inputs := bootInputs(t)
	bundle := buildJobBundle(t, os.Environ())
	programs := []string{"init", "job", "launcher", "stackfork-guest"}
	// A diskless boot needs only these six files.
	kernel := copyJobFiles(t, inputs, jobKernelNames()...)
	owner, held := servePipe(t)
	defer held.Close()
	run := func(t *testing.T, dir string, owned bool, args ...string) (int, string, string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(dir, "stackfork-guest"), args...)
		cmd.Dir, cmd.Env = "/", []string{}
		// The caller never answers here, so only the checks before the handoff
		// count. Without an owner, descriptor 3 is no pipe.
		own, peer := jobPair(t)
		defer own.Close()
		cmd.ExtraFiles = []*os.File{nil, peer}
		if owned {
			cmd.ExtraFiles[0] = owner
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		cmd.Run()
		return cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()
	}
	expect := func(t *testing.T, name string, code int, stdout, stderr string) func(int, string, string) {
		return func(gotCode int, gotOut, gotErr string) {
			t.Helper()
			if gotCode != code || gotOut != stdout || gotErr != stderr {
				t.Errorf("%s: exit %d with %d and %d bytes", name, gotCode, len(gotOut), len(gotErr))
			}
		}
	}

	t.Run("arguments", func(t *testing.T) {
		dir := newEndpoint(t).dir
		valid := []string{"serve-job-owned", "-boot-inputs", kernel, dir}
		for name, args := range map[string][]string{
			"nothing":         nil,
			"no paths":        valid[:1],
			"no endpoint":     valid[:3],
			"no inputs":       {"serve-job-owned", dir},
			"two endpoints":   append(slices.Clone(valid), dir),
			"two inputs":      slices.Insert(slices.Clone(valid), 1, "-boot-inputs", kernel),
			"unknown option":  slices.Insert(slices.Clone(valid), 1, "-visits", "1"),
			"check path":      {"check-job-inputs", dir},
			"other workload":  {"check-status-inputs"},
			"API command":     {"check", "-boot-inputs", kernel, dir, dir},
			"pair command":    {"pair-owned", "-boot-inputs", kernel, dir, dir, dir, dir},
			"status command":  {"serve-status-owned", "-boot-inputs", kernel, dir, dir},
			"job with files":  slices.Insert(slices.Clone(valid), 1, "-blobs", dir),
			"hello, no files": {"serve-hello-owned", "-boot-inputs", kernel, dir},
			"hello, no boot":  {"serve-hello-owned", "-blobs", dir, dir},
			"hello, empty":    {"serve-hello-owned", "-boot-inputs", kernel, "-blobs", "", dir},
			"hello, twice":    {"serve-hello-owned", "-boot-inputs", kernel, "-blobs", dir, "-blobs", dir, dir},
			"hello, no place": {"serve-hello-owned", "-boot-inputs", kernel, "-blobs", dir},
			"hello, command":  {"serve-hello-owned", "-boot-inputs", kernel, "-blobs", dir, dir, "/hello"},
			"files to check":  {"check-job-inputs", "-blobs", dir},
		} {
			expect(t, name, 2, "", jobHelperUsage)(run(t, bundle, true, args...))
		}
		if !holdsNames(dir) {
			t.Error("a usage error changed the endpoint directory")
		}
	})
	t.Run("inputs", func(t *testing.T) {
		expect(t, "local files", 0, "verified local job files\n", "")(run(t, bundle, false, "check-job-inputs"))
		expect(t, "boot files", 0, "verified job boot inputs\n", "")(run(t, bundle, false, "check-job-inputs", "-boot-inputs", kernel))
	})
	// serve starts the helper and expects a refusal before any publication.
	refused := func(t *testing.T, name, bundle, kernel string, owned bool) {
		t.Helper()
		e := newEndpoint(t)
		expect(t, name, 1, "", jobHelperRefused)(run(t, bundle, owned, "serve-job-owned", "-boot-inputs", kernel, e.dir))
		e.checkGone(t)
		if _, err := os.Lstat(filepath.Join(bundle, "boot")); !os.IsNotExist(err) {
			t.Error("kept the boot files", name)
		}
	}
	t.Run("changed_files", func(t *testing.T) {
		for _, name := range []string{"init", "job", "launcher"} {
			changed := copyJobFiles(t, bundle, programs...)
			damage(t, filepath.Join(changed, name))
			expect(t, name, 1, "", "invalid job trial inputs\n")(run(t, changed, false, "check-job-inputs"))
			refused(t, name, changed, kernel, true)
		}
		for _, name := range jobKernelNames() {
			changed := copyJobFiles(t, kernel, jobKernelNames()...)
			damage(t, filepath.Join(changed, name))
			expect(t, name, 1, "", "invalid job trial inputs\n")(run(t, bundle, false, "check-job-inputs", "-boot-inputs", changed))
			refused(t, name, bundle, changed, true)
		}
	})
	// The real build has the digests of the official image, and no other image
	// can take their place.
	t.Run("hello_inputs", func(t *testing.T) {
		names, dir := guest.HelloBlobs(), physicalTemp(t)
		other := writeHelloImage(t, physicalTemp(t), helloText("not a program\n"))
		for i, name := range names {
			data, err := os.ReadFile(filepath.Join(other.dir, other.names[i]))
			if err != nil {
				t.Fatal("missing a test image file")
			}
			writeTrialFile(t, filepath.Join(dir, name), data)
		}
		for name, blobs := range map[string]string{"renamed": dir, "other image": other.dir, "missing": dir + "-missing", "relative": "blobs", "unclean": dir + "/."} {
			e := newEndpoint(t)
			expect(t, name, 1, "", jobHelperRefused)(run(t, bundle, true, "serve-hello-owned", "-boot-inputs", kernel, "-blobs", blobs, e.dir))
			e.checkGone(t)
			if _, err := os.Lstat(filepath.Join(bundle, "boot")); !os.IsNotExist(err) {
				t.Error("kept the boot files", name)
			}
		}
	})
	t.Run("no_owner", func(t *testing.T) { refused(t, "no owner", bundle, kernel, false) })
	t.Run("used_endpoint", func(t *testing.T) {
		e := newEndpoint(t)
		path := filepath.Join(e.dir, "other")
		if err := os.WriteFile(path, []byte("kept"), 0600); err != nil {
			t.Fatal(err)
		}
		expect(t, "used", 1, "", jobHelperRefused)(run(t, bundle, true, "serve-job-owned", "-boot-inputs", kernel, e.dir))
		if data, err := os.ReadFile(path); err != nil || string(data) != "kept" {
			t.Error("changed another file")
		}
	})
	t.Run("no_handoff", func(t *testing.T) {
		e := newEndpoint(t)
		cmd := exec.CommandContext(t.Context(), filepath.Join(bundle, "stackfork-guest"), "serve-job-owned", "-boot-inputs", kernel, e.dir)
		var stdout, stderr bytes.Buffer
		cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr, cmd.ExtraFiles = "/", []string{}, &stdout, &stderr, []*os.File{owner}
		cmd.Run()
		if cmd.ProcessState.ExitCode() != 1 || stdout.Len() != 0 || stderr.String() != jobHelperRefused {
			t.Error("unexpected end", cmd.ProcessState.ExitCode(), stdout.Len(), stderr.Len())
		}
		if !holdsNames(e.dir) {
			t.Error("left a file without a handoff")
		}
	})
	noBoot := func(t *testing.T) {
		t.Helper()
		if _, err := os.Lstat(filepath.Join(bundle, "boot")); !os.IsNotExist(err) {
			t.Error("kept the boot files")
		}
	}
	for _, name := range []string{"lost_owner", "interrupted"} {
		t.Run(name, func(t *testing.T) {
			h := startJobHelper(t, bundle, kernel)
			h.admit(t)
			if !h.ping(t, 10*time.Second) {
				t.Error("refused a client after the admission")
			}
			if name == "lost_owner" {
				h.own.Close()
			} else if h.cmd.Process.Signal(os.Interrupt) != nil {
				t.Fatal("cannot interrupt the helper")
			}
			h.failed(t)
			noBoot(t)
		})
	}
	// The caller looks at the files late, or never.
	t.Run("not_admitted", func(t *testing.T) {
		h := startJobHelper(t, bundle, kernel)
		if h.ping(t, 300*time.Millisecond) {
			t.Error("answered a client before the handoff")
		}
		h.handoff.Close()
		h.failed(t)
		noBoot(t)
	})
	t.Run("replaced_boot", func(t *testing.T) {
		h := startJobHelper(t, bundle, kernel)
		h.admit(t)
		moved, marker := filepath.Join(physicalTemp(t), "moved"), filepath.Join(h.packed.dir, "marker")
		if os.Rename(h.packed.dir, moved) != nil || os.Mkdir(h.packed.dir, 0700) != nil || os.WriteFile(marker, []byte("kept"), 0600) != nil {
			t.Fatal("cannot replace the boot directory")
		}
		defer os.RemoveAll(h.packed.dir)
		if h.cmd.Process.Signal(os.Interrupt) != nil {
			t.Fatal("cannot interrupt the helper")
		}
		h.failed(t)
		checkKept(t, marker)
		if !holdsNames(moved) {
			t.Error("left private files in the moved boot directory")
		}
	})
}

// TestJobArchive compares the archive with what the system's cpio reads.
func TestJobArchive(t *testing.T) {
	entries := []appFile{{name: "folder/"}, {"folder/one", []byte("1")}, {"two", []byte("22")}, {"empty", nil}, {"four", []byte("4444")}, {"init", bytes.Repeat([]byte("i"), 5001)}}
	var archive bytes.Buffer
	if err := writeArchive(t.Context(), &archive, entries); err != nil {
		t.Fatal(err)
	}
	dir := physicalTemp(t)
	unpack := exec.CommandContext(t.Context(), "/usr/bin/cpio", "-i", "-d")
	unpack.Dir, unpack.Env, unpack.Stdin = dir, []string{}, &archive
	if err := unpack.Run(); err != nil {
		t.Fatal("cpio refused the archive", err)
	}
	if !holdsNames(dir, "empty", "folder", "four", "init", "two") || !holdsNames(filepath.Join(dir, "folder"), "one") {
		t.Error("unexpected names in the archive")
	}
	for _, entry := range entries {
		info, err := os.Lstat(filepath.Join(dir, entry.name))
		if err != nil {
			t.Error("missing", entry.name)
			continue
		}
		want := os.FileMode(0600)
		if info.IsDir() || entry.name == "init" {
			want = 0700
		}
		if info.Mode().Perm() != want {
			t.Error("unexpected mode of", entry.name)
		}
		if info.IsDir() {
			continue
		}
		if data, err := os.ReadFile(filepath.Join(dir, entry.name)); err != nil || !bytes.Equal(data, entry.body) {
			t.Error("changed", entry.name)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := writeArchive(ctx, io.Discard, entries); err != context.Canceled {
		t.Error("wrote an archive after a cancellation")
	}
}
