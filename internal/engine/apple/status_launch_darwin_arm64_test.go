//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// The build number in the supplied record selects what the fake guest does.
const (
	fakeStored    uint32 = iota + 1
	fakeSilent           // keeps the write and never replies
	fakeLost             // exits before the reply
	fakeOther            // returns another record
	fakeExtraJob         // reports two running jobs
	fakeUnclean          // exits with an error after shutdown
	fakeUnwritten        // replies without writing the disk
	fakeReplaced         // leaves another file at the disk's name

	// Added to a mode, this stores the record normally and applies the
	// mode when a later boot reads it.
	fakeOnRead uint32 = 100

	// Each of these moves the fault of a read boot one read later. Only a
	// warm guest has more than one read.
	fakeLater uint32 = 1000
)

const (
	fakeReceived = "received"    // launcher PID, in the boot directory once the first call arrives
	fakeFault    = "guest-fault" // only for test output, in the journal or beside fakeReads
	fakeReads    = "guest-reads" // challenges of read boots, beside their private copies
	fakeWarm     = "guest-warm"  // launcher PIDs of warm boots, beside fakeReads
)

// The test binary also acts as the pinned launcher. This exercises the
// real packing, process, relay and exit code without starting a VM.
func init() {
	if len(os.Args) != 3 || filepath.Base(os.Args[0]) != "launcher" || os.Args[1] != "volume" {
		return
	}
	dir := filepath.Dir(os.Args[0])
	if err := fakeStatusGuest(dir, os.Args[2]); err != nil {
		where := filepath.Dir(dir)
		if os.Args[2] != "status:create" {
			where = filepath.Dir(where) // the private copy goes away
		}
		os.WriteFile(filepath.Join(where, fakeFault), []byte(err.Error()), 0600)
		os.Exit(3)
	}
	os.Exit(0)
}

func guestFault(s statusTrial) string {
	data, _ := os.ReadFile(filepath.Join(s.journal, fakeFault))
	return string(data)
}

func fakeStatusGuest(dir, phase string) error {
	limit, reads := 10*time.Second, 1
	if phase == "status:restore" {
		// Like guest init, serve the whole series. The limit is the real one.
		limit, reads = 15*time.Second, buildstatus.SeriesLimit
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	// The keys may exist only inside the boot archive.
	for _, name := range []string{"boot-key", "status-trial"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			return errors.New("loose boot key " + name)
		}
	}
	root := filepath.Join(dir, "guest")
	if err := os.Mkdir(root, 0700); err != nil {
		return err
	}
	archive, err := os.Open(filepath.Join(dir, "initrd"))
	if err != nil {
		return err
	}
	defer archive.Close()
	unpack := exec.CommandContext(ctx, "/usr/bin/cpio", "-i", "-d")
	unpack.Dir, unpack.Stdin = root, archive
	if err := unpack.Run(); err != nil {
		return err
	}
	for name := range kernelFiles(true) {
		where := root
		if name == "Image" {
			where = dir
		}
		if _, err := os.Stat(filepath.Join(where, name)); err != nil {
			return err
		}
	}
	files := map[string][]byte{}
	for _, name := range []string{"init", "phase", "boot-key", "status-trial"} {
		if files[name], err = os.ReadFile(filepath.Join(root, name)); err != nil {
			return err
		}
	}
	key, trial := files["boot-key"], files["status-trial"]
	if string(files["phase"]) != phase || len(key) != 32 || len(trial) != 96+len(phase) || string(trial[96:]) != phase {
		return errors.New("wrong boot files")
	}
	if err := guest.VerifyStatusImage(ctx, os.DirFS(filepath.Join(root, "application")), root); err != nil {
		return err
	}
	entry := string(trial[64:96])
	record, err := buildstatus.ParseRecord(entry)
	if err != nil {
		return err
	}
	mode, faulty, creating := record.Build%fakeLater, int(record.Build/fakeLater), phase == "status:create"
	switch {
	case creating && mode > fakeOnRead:
		mode = fakeStored
	case !creating && mode > fakeOnRead:
		mode -= fakeOnRead
	case !creating:
		mode = fakeStored
	}

	wire := os.NewFile(3, "host")
	conn, err := net.FileConn(wire)
	wire.Close()
	if err != nil {
		return err
	}
	identity := sha256.Sum256(append(trial[32:96:96], guest.StatusPin...))
	link, err := probe.OpenStatus(phase, identity, conn, relay.Guest, relay.Key(trial[:32]))
	if err != nil {
		return err
	}
	defer link.Close()
	volume := filepath.Join(dir, "volume.img")
	pid := []byte(strconv.Itoa(os.Getpid()))
	received := func() error { return os.WriteFile(filepath.Join(dir, fakeReceived), pid, 0600) }
	if reads > 1 {
		if err := appendFakeLine(filepath.Join(dir, "..", "..", fakeWarm), pid); err != nil {
			return err
		}
	}
	// The first call of a boot carries the selected fault, or a later read.
	fault := func(call context.Context, request []byte) ([]byte, error) {
		switch mode {
		case fakeSilent:
			<-call.Done()
			return nil, call.Err()
		case fakeLost:
			os.Exit(0)
		case fakeOther:
			record.Result = "passed"
		}
		return buildstatus.Reply(string(request), record)
	}
	var answered atomic.Int32
	serve := func() error {
		if creating {
			err := link.Respond(ctx, 1, func(call context.Context, request []byte) ([]byte, error) {
				if string(request) != entry {
					return nil, errors.New("wrong create request")
				}
				if mode != fakeUnwritten {
					if err := writeFakeRecord(volume, request); err != nil {
						return nil, err
					}
				}
				if err := received(); err != nil {
					return nil, err
				}
				return fault(call, request)
			})
			if err != nil {
				return err
			}
		}
		// A read boot serves only this slot, so any write request fails.
		for turn := range reads {
			err := link.Respond(ctx, 2, func(call context.Context, request []byte) ([]byte, error) {
				defer answered.Add(1)
				if string(request) == entry {
					return nil, errors.New("read without a fresh challenge")
				}
				if creating {
					return buildstatus.Reply(string(request), record)
				}
				if turn == 0 {
					if err := mountFakeDisk(volume, entry, mode != fakeUnwritten); err != nil {
						return nil, err
					}
				}
				if err := appendFakeLine(filepath.Join(dir, "..", "..", fakeReads), request); err != nil {
					return nil, err
				}
				if turn == 0 {
					if err := received(); err != nil {
						return nil, err
					}
				}
				if turn != faulty {
					return buildstatus.Reply(string(request), record)
				}
				return fault(call, request)
			})
			if err != nil {
				return err
			}
		}
		return nil
	}
	var served chan error
	err = control.Serve(ctx, link, control.Key(key), func() control.Status {
		// The first callback follows an authenticated status request.
		if served == nil {
			served = make(chan error, 1)
			go func() { served <- serve() }()
		}
		running := uint32(1)
		if mode == fakeExtraJob && int(answered.Load()) >= faulty {
			running = 2
		}
		return control.Status{Running: running, MemoryBytes: 1 << 20}
	})
	if err != nil {
		return err
	}
	if err := <-served; err != nil {
		return err
	}
	switch mode {
	case fakeUnclean:
		return errors.New("unclean exit")
	case fakeReplaced:
		data, err := os.ReadFile(volume)
		if err != nil {
			return err
		}
		if err := os.WriteFile(volume+".new", data, 0600); err != nil {
			return err
		}
		return os.Rename(volume+".new", volume)
	}
	return nil
}

func writeFakeRecord(volume string, record []byte) error {
	disk, err := os.OpenFile(volume, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	_, err = disk.WriteAt(record, 4096)
	return errors.Join(err, disk.Close())
}

// mountFakeDisk requires the record from the create boot. A real mount
// also changes filesystem metadata, which touch imitates.
func mountFakeDisk(volume, entry string, touch bool) error {
	disk, err := os.OpenFile(volume, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	got := make([]byte, len(entry))
	_, err = disk.ReadAt(got, 4096)
	if err == nil && string(got) != entry {
		err = errors.New("disk without the stored record")
	}
	if err == nil && touch {
		_, err = disk.WriteAt([]byte("mounted"), 8192)
	}
	return errors.Join(err, disk.Close())
}

func appendFakeLine(path string, line []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(append(slices.Clone(line), '\n'))
	return errors.Join(err, file.Close())
}

// Compile the pinned program once. These tests never run in parallel.
var fakeStatusProgram []byte

// fakeStatusBundle pins placeholder boot files for this test. The status
// program is the real one, because its digest is a constant.
func fakeStatusBundle(t *testing.T) (bundle, kernel string) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	dir := physicalTemp(t)
	bundle, kernel = filepath.Join(dir, "bundle"), filepath.Join(dir, "kernel")
	for _, path := range []string{bundle, kernel} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	pins := [...]string{initPin, launcherPin, blankPin}
	savedInputs, savedModules := inputs, diskModules
	t.Cleanup(func() {
		initPin, launcherPin, blankPin = pins[0], pins[1], pins[2]
		inputs, diskModules = savedInputs, savedModules
	})
	if fakeStatusProgram == nil {
		fakeStatusProgram = buildStatus(t)
	}
	blank := make([]byte, 32<<20)
	program := []byte("placeholder init")
	writeTrialFile(t, filepath.Join(bundle, "launcher"), launcher)
	writeTrialFile(t, filepath.Join(bundle, "init"), program)
	writeTrialFile(t, filepath.Join(bundle, "blank.img"), blank)
	writeTrialFile(t, filepath.Join(bundle, "status"), fakeStatusProgram)
	initPin, launcherPin, blankPin = digest(program), digest(launcher), digest(blank)
	replace := func(files map[string]string) map[string]string {
		result := map[string]string{}
		for name := range files {
			data := []byte("placeholder " + name)
			writeTrialFile(t, filepath.Join(kernel, name), data)
			result[name] = digest(data)
		}
		return result
	}
	inputs, diskModules = replace(inputs), replace(diskModules)
	return bundle, kernel
}

// Build the real helper and run it on disposable checkouts. Each command is
// a new process. One more read uses the test's own launcher on a backup.
func TestStatusCreateHelper(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	kernel, err := filepath.EvalSymlinks(os.Getenv("STACKFORK_VM_INPUTS"))
	if err != nil {
		t.Fatal("set STACKFORK_VM_INPUTS to the verified kernel and module directory", err)
	}
	formatter := os.Getenv("STACKFORK_VM_MKE2FS")
	if !filepath.IsAbs(formatter) {
		t.Fatal("expected an absolute mke2fs path")
	}
	work := physicalTemp(t)
	bundle := filepath.Join(work, "bundle")
	if out, err := exec.CommandContext(ctx, "../../../scripts/build-guest-trial.sh", "--status", bundle, formatter).CombinedOutput(); err != nil {
		t.Fatalf("build status trial: %v\n%s", err, out)
	}
	command := func(stdin io.Reader, args ...string) (*exec.Cmd, *bytes.Buffer, *bytes.Buffer) {
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, filepath.Join(bundle, "stackfork-guest"), args...)
		cmd.Dir, cmd.Env = work, []string{}
		cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &stdout, &stderr
		return cmd, &stdout, &stderr
	}
	run := func(t *testing.T, stdin io.Reader, code int, wantOut, wantErr string, args ...string) {
		t.Helper()
		cmd, stdout, stderr := command(stdin, args...)
		err := cmd.Run()
		// Exact output also proves that the record is never printed.
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || stdout.String() != wantOut || stderr.String() != wantErr {
			t.Fatalf("status helper: %v %q %q", err, stdout, stderr)
		}
		if left := helperCopies(t, cmd); len(left) != 0 {
			t.Fatal("helper kept its copy of the disk", left)
		}
	}
	const (
		usage   = "usage: stackfork-guest create-status -boot-inputs DIR ROOT STATE_DIR\n"
		refused = "guest status create refused\n"
		failed  = "guest status create failed, do not retry this preparation\n"
		stored  = "status record stored and read back\n"
		silent  = "status record stored, but the result was not printed\n"

		readUsage  = "usage: stackfork-guest read-status -boot-inputs DIR ROOT STATE_DIR\n"
		verified   = "status record verified\n"
		unverified = "status record not verified\n"
	)
	create := func(s statusTrial) []string {
		return []string{"create-status", "-boot-inputs", kernel, s.root, s.base}
	}
	read := func(s statusTrial) []string {
		return []string{"read-status", "-boot-inputs", kernel, s.root, s.base}
	}

	t.Run("refusals", func(t *testing.T) {
		s := newStatusTrial(t)
		entry := statusClaims[0].encoded
		before := s.tree(t)
		run(t, strings.NewReader(entry), 2, "", usage, "create-status", s.root, s.base)
		run(t, strings.NewReader(entry), 2, "", usage, "create-status", "-boot-inputs", kernel, s.root)
		run(t, strings.NewReader(entry), 2, "", usage, "create-status", "-boot-inputs", kernel, s.root, s.base, entry)
		run(t, strings.NewReader(""), 1, "", refused, create(s)...)
		run(t, strings.NewReader(entry+"\n"), 1, "", refused, create(s)...)
		run(t, strings.NewReader(strings.Repeat(entry, 20)), 1, "", refused, create(s)...)
		run(t, strings.NewReader(entry), 1, "", refused, "create-status", "-boot-inputs", work, s.root, s.base)
		// A valid record without EOF must time out.
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		if _, err := w.WriteString(entry); err != nil {
			t.Fatal(err)
		}
		run(t, r, 1, "", refused, create(s)...)
		s.unclaimed(t)
		if s.tree(t) != before {
			t.Fatal("refusal changed the preparation")
		}
	})

	t.Run("interrupted", func(t *testing.T) {
		s := newStatusTrial(t)
		cmd, stdout, stderr := command(strings.NewReader(statusClaims[0].encoded), create(s)...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exit := make(chan error, 1)
		go func() { exit <- cmd.Wait() }()
		for {
			if _, err := os.Lstat(filepath.Join(s.journal, "boot")); err == nil {
				break
			}
			select {
			case err := <-exit:
				t.Fatalf("exited before the boot: %v %q", err, stderr)
			case <-time.After(5 * time.Millisecond):
			}
		}
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		<-exit
		if cmd.ProcessState.ExitCode() != 1 || stdout.Len() != 0 || stderr.String() != failed {
			t.Fatalf("interrupted helper: %v %q %q", cmd.ProcessState, stdout, stderr)
		}
		s.checkUnfinished(t)
		before := s.tree(t)
		run(t, strings.NewReader(statusClaims[0].encoded), 1, "", refused, create(s)...)
		if s.tree(t) != before {
			t.Fatal("second attempt changed the evidence")
		}
	})

	// Without a reader for the refusal, only a signal can end the helper.
	t.Run("blocked output", func(t *testing.T) {
		s := newStatusTrial(t)
		before := s.tree(t)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()
		if err := w.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		filled, err := w.Write(make([]byte, 1<<20))
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal("expected a full pipe", filled, err)
		}
		path := filepath.Join(physicalTemp(t), "record")
		writeTrialFile(t, path, []byte(statusClaims[0].encoded+"\n"))
		input, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer input.Close()
		cmd, stdout, _ := command(input, create(s)...)
		cmd.Stderr = w
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exit := make(chan error, 1)
		go func() { exit <- cmd.Wait() }()
		limit := time.After(20 * time.Second)
		for running := true; running; {
			// The helper shares this offset. It catches signals before it
			// reads, so an earlier signal would prove nothing. One during
			// the work only cancels it, so keep sending.
			if at, err := input.Seek(0, io.SeekCurrent); err == nil && at > 0 {
				cmd.Process.Signal(syscall.SIGTERM)
			}
			select {
			case <-exit:
				running = false
			case <-limit:
				cmd.Process.Kill()
				<-exit
				t.Fatal("no exit on a signal during blocked output")
			case <-time.After(5 * time.Millisecond):
			}
		}
		if status := cmd.ProcessState.Sys().(syscall.WaitStatus); !status.Signaled() || status.Signal() != syscall.SIGTERM || stdout.Len() != 0 {
			t.Fatalf("blocked helper: %v %q", cmd.ProcessState, stdout)
		}
		w.Close()
		if data, err := io.ReadAll(r); err != nil || !bytes.Equal(data, make([]byte, filled)) {
			t.Fatal("helper wrote to a full pipe", len(data), filled, err)
		}
		s.unclaimed(t)
		if s.tree(t) != before {
			t.Fatal("refusal changed the preparation")
		}
	})

	t.Run("closed output", func(t *testing.T) {
		s := newStatusTrial(t)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer w.Close()
		r.Close()
		cmd, _, stderr := command(strings.NewReader(statusClaims[0].encoded), create(s)...)
		cmd.Stdout = w
		err = cmd.Run()
		// SIGPIPE may end the helper before it can report the lost output.
		if cmd.ProcessState == nil || cmd.ProcessState.Success() || stderr.Len() != 0 && stderr.String() != silent {
			t.Fatalf("closed output: %v %q", err, stderr)
		}
		s.checkStored(t, statusClaims[0].encoded)
		before := s.tree(t)
		run(t, strings.NewReader(statusClaims[0].encoded), 1, "", refused, create(s)...)
		if s.tree(t) != before {
			t.Fatal("second attempt changed the stored state")
		}
	})

	for _, claim := range statusClaims {
		t.Run(claim.name, func(t *testing.T) {
			s := newStatusTrial(t)
			run(t, strings.NewReader(claim.encoded), 0, stored, "", create(s)...)
			disk := s.checkStored(t, claim.encoded)
			before := s.tree(t)
			for _, again := range statusClaims {
				run(t, strings.NewReader(again.encoded), 1, "", refused, create(s)...)
			}
			if claim.name == "failed" {
				p, err := readPreparedStatus(s.root, s.base)
				if err != nil {
					t.Fatal(err)
				}
				private := physicalTemp(t)
				if err := os.Chmod(private, 0700); err != nil {
					t.Fatal(err)
				}
				backup := filepath.Join(private, "volume.img")
				if err := recovery.CopyDisk(ctx, filepath.Join(s.journal, "volume.img"), backup, disk); err != nil {
					t.Fatal(err)
				}
				session, err := newStatusSession("status:resume", p.owner(), claim.record)
				if err != nil {
					t.Fatal(err)
				}
				runBoot(t, false, backup, session.phase, nil, nil, &statusBoot{session, disk})
			}
			if s.tree(t) != before {
				t.Fatal("a later attempt or read changed the stored state")
			}

			evidence := s.evidence(t)
			unchanged := func(t *testing.T) {
				t.Helper()
				if s.evidence(t) != evidence {
					t.Fatal("read changed the preparation")
				}
			}
			t.Run("read", func(t *testing.T) {
				for range 2 {
					run(t, strings.NewReader(claim.encoded), 0, verified, "", read(s)...)
					unchanged(t)
				}
				for _, other := range statusClaims {
					if other.encoded != claim.encoded {
						run(t, strings.NewReader(other.encoded), 1, "", unverified, read(s)...)
						unchanged(t)
					}
				}
			})
			if claim.name != "passed" {
				return
			}

			t.Run("read refusals", func(t *testing.T) {
				entry := claim.encoded
				run(t, strings.NewReader(entry), 2, "", readUsage, "read-status", s.root, s.base)
				run(t, strings.NewReader(entry), 2, "", readUsage, "read-status", "-boot-inputs", kernel, s.root, s.base, entry)
				run(t, strings.NewReader(""), 1, "", unverified, read(s)...)
				run(t, strings.NewReader(entry+"\n"), 1, "", unverified, read(s)...)
				run(t, strings.NewReader(entry), 1, "", unverified, "read-status", "-boot-inputs", work, s.root, s.base)
				unused := newStatusTrial(t)
				run(t, strings.NewReader(entry), 1, "", unverified, read(unused)...)
				unused.unclaimed(t)
				owner, err := recovery.OpenCommitted(s.journal)
				if err != nil {
					t.Fatal(err)
				}
				run(t, strings.NewReader(entry), 1, "", unverified, read(s)...)
				if err := owner.Close(); err != nil {
					t.Fatal(err)
				}
				unchanged(t)
			})

			t.Run("read interrupted", func(t *testing.T) {
				cmd, stdout, stderr := command(strings.NewReader(claim.encoded), read(s)...)
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				exit := make(chan error, 1)
				go func() { exit <- cmd.Wait() }()
				// Wait for the packed boot files, right before the launch.
				for booting := false; !booting; {
					for _, dir := range helperCopies(t, cmd) {
						_, err := os.Lstat(filepath.Join(dir, "boot", "volume.img"))
						booting = booting || err == nil
					}
					select {
					case err := <-exit:
						t.Fatalf("exited before the boot: %v %q", err, stderr)
					case <-time.After(5 * time.Millisecond):
					}
				}
				if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				<-exit
				if cmd.ProcessState.ExitCode() != 1 || stdout.Len() != 0 || stderr.String() != unverified {
					t.Fatalf("interrupted read: %v %q %q", cmd.ProcessState, stdout, stderr)
				}
				if left := helperCopies(t, cmd); len(left) != 0 {
					t.Fatal("interrupted read kept its copy of the disk", left)
				}
				unchanged(t)
				run(t, strings.NewReader(claim.encoded), 0, verified, "", read(s)...)
				unchanged(t)
			})

			testStatusServe(t, serveHelper{statusTrial: s, ctx: ctx, work: work, bundle: bundle, kernel: kernel, entry: claim.encoded})
			unchanged(t)
		})
	}
}

// helperCopies lists the private copies of a disk that one helper process
// still has.
func helperCopies(t *testing.T, cmd *exec.Cmd) []string {
	t.Helper()
	return processCopies(t, cmd.Process.Pid)
}

// processCopies is helperCopies for a helper that another process started.
func processCopies(t *testing.T, pid int) []string {
	t.Helper()
	left, err := filepath.Glob("/private/tmp/sf-read-" + strconv.Itoa(pid) + "-*")
	if err != nil {
		t.Fatal(err)
	}
	return left
}
