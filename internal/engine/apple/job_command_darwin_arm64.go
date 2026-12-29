package apple

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

var (
	// ErrJobRefused reports a call that published no endpoint. The helper
	// admits no client before the publication, so no guest started.
	ErrJobRefused = errors.New("guest job refused")

	// ErrJobUnused reports an endpoint that closed before any client created
	// the job. No guest started.
	ErrJobUnused = errors.New("guest job unused")

	// ErrJobUnconfirmed reports a published endpoint without a confirmed
	// result. The job may have run. Never trust the output of its client.
	ErrJobUnconfirmed = errors.New("unconfirmed guest job")

	// ErrJobCleanup reports a delivered result with private files left on
	// disk.
	ErrJobCleanup = errors.New("guest job files not removed")

	// ErrJobLeftover joins the error of a failed call that left private files
	// on disk.
	ErrJobLeftover = errors.New("guest job files left after a failure")
)

const (
	// JobDelivered is the helper's last line after a delivered result, a clean
	// guest exit and the removal of its files.
	JobDelivered = "guest job delivered"

	// JobUnused is the helper's only diagnostic with a cause of its own.
	JobUnused = "guest job unused"

	jobVerb   = "serve-job-owned"
	helloVerb = "serve-hello-owned"

	// jobPrepareLimit starts before the first copy and ends with the checked
	// handoff of the helper. The helper also applies it to its own part.
	jobPrepareLimit = 30 * time.Second

	// jobLimit covers the preparation, the wait for a client, its setup, the
	// run, the delivery and the shutdown. Each of them has a shorter limit, and
	// they add up to less than this.
	jobLimit = 4 * time.Minute

	// jobStop is the time that an interrupted helper gets. A client that reads
	// no reply can use five seconds of it, and the connections four more.
	jobStop = 15 * time.Second
)

// RunJob asks a private copy of the pinned helper to serve the approved guest
// job to one Docker client on a new private socket. The caller supplies the
// digest from a trusted build. The helper checks its own files and the boot
// inputs again, and owns the socket and the VM.
//
// It writes the socket's URL to out in one Write once the helper is ready, and
// nothing else. The call gives up on a blocked write after three seconds, and
// the line can still come out later. To withdraw the endpoint, end ctx and wait
// for the return.
//
// The preparation has one limit, from before the first copy until the URL. It
// stops waiting for a source file on a stalled volume, and no copy continues
// after that. It can't interrupt a system call on the private files.
//
// A nil error means that the client's socket accepted the complete output and
// exit status of the only run, that the guest ended cleanly and that every
// private file is gone. The exit status of the job itself doesn't matter. The
// helper has exited in every case. If this process dies, the helper stops its
// guest, removes the socket and exits, but its private copy stays on disk.
func RunJob(ctx context.Context, bundle string, pin [32]byte, boot string, out io.Writer) error {
	return jobCommand{stage: stageJob, prepare: jobPrepareLimit, limit: jobLimit, stop: jobStop, print: statusPrintLimit}.run(ctx, bundle, pin, boot, out)
}

// RunHello is RunJob for the official linux/arm64 hello-world image. blobs is
// the directory with its three files, named by their SHA-256. The helper reads
// and checks them before the URL, and has the only digests that it accepts. The
// Docker client must ask for hello-world, without a tag.
func RunHello(ctx context.Context, bundle string, pin [32]byte, boot, blobs string, out io.Writer) error {
	return jobCommand{stage: stageJob, hello: true, blobs: blobs, prepare: jobPrepareLimit, limit: jobLimit, stop: jobStop, print: statusPrintLimit}.run(ctx, bundle, pin, boot, out)
}

type jobCommand struct {
	hello                       bool   // Serve hello-world and not the test job.
	blobs                       string // only for hello
	stage                       func(ctx context.Context, bundle string, files *jobDir, pin [32]byte) error
	prepare, limit, stop, print time.Duration
}

// stageJob makes the private copy. Never execute a source path. The helper
// checks the other three files against its own digests.
func stageJob(ctx context.Context, bundle string, files *jobDir, pin [32]byte) error {
	for _, name := range []string{probeCommand, "init", "launcher", "job"} {
		mode := os.FileMode(0600)
		if name == probeCommand {
			mode = 0500
		}
		source := func() (*os.File, int64, error) {
			if err := checkBundleDir(bundle); err != nil {
				return nil, 0, err
			}
			return openProbeFile(bundle, name)
		}
		if err := files.write(name, mode, func(w io.Writer) error { return copySource(ctx, source, w) }); err != nil {
			return err
		}
	}
	helper := files.files[0]
	if helper.sum != hex.EncodeToString(pin[:]) {
		return errProbeBundle
	}
	return checkProbeBuild(helper.file)
}

// run starts the helper at most once.
func (c jobCommand) run(ctx context.Context, bundle string, pin [32]byte, boot string, out io.Writer) (result error) {
	paths, args := []string{bundle, boot}, []string{jobVerb, "-boot-inputs", boot}
	if c.hello {
		paths, args = append(paths, c.blobs), []string{helloVerb, "-boot-inputs", boot, "-blobs", c.blobs}
	}
	for _, path := range paths {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return ErrJobRefused
		}
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(ErrJobRefused, err)
	}
	call, cancel := context.WithTimeout(ctx, c.limit)
	defer cancel()
	prepare, done := context.WithTimeout(call, c.prepare)
	defer done()

	// All of these removals run after the helper has been reaped.
	leftover := func(err error) {
		if err == nil {
			return
		}
		if result == nil {
			result = ErrJobCleanup
		} else if !errors.Is(result, ErrJobCleanup) && !errors.Is(result, ErrJobLeftover) {
			result = errors.Join(result, ErrJobLeftover)
		}
	}
	files, err := makeJobDir("sf-job-")
	if err != nil {
		return errors.Join(ErrJobRefused, err)
	}
	defer func() { leftover(files.remove()) }()
	if err := c.stage(prepare, bundle, files, pin); err != nil {
		return errors.Join(ErrJobRefused, err)
	}
	// The socket has its own directory, which holds nothing else.
	private, err := makeJobDir("sf-docker-")
	if err != nil {
		return errors.Join(ErrJobRefused, err)
	}
	endpoint := &jobEndpoint{private}
	// The helper removes the socket and its boot files. These two cover a
	// helper that was killed after the handoff. Before that, only the helper
	// knows its files, so anything that it left stays and counts as a leftover.
	defer func() { leftover(endpoint.remove()) }()
	var packed *jobDir
	defer func() {
		if packed != nil {
			leftover(packed.remove())
		}
	}()

	handoff, peer, err := jobSocket()
	if err != nil {
		return errors.Join(ErrJobRefused, err)
	}
	defer handoff.Close()
	defer peer.Close()
	// An expired preparation ends the wait for the record and stops the helper.
	listening := limitConn(prepare, handoff)
	defer listening()
	preparing := context.AfterFunc(prepare, cancel)
	// Wait returns after the last call of publish, so published needs no lock.
	published := false
	output := &pairOutput{
		want: endpoint.line() + JobDelivered + "\n", urls: len(endpoint.line()), stop: cancel,
		publish: func(line string) (err error) {
			// A failure also ends the helper's wait for the admission.
			defer func() {
				if err != nil {
					handoff.Close()
				}
			}()
			record, err := readJobRecord(handoff)
			if err != nil {
				return err
			}
			// Keep what the helper created, also if it's no longer there. The
			// removal then leaves a replacement alone.
			err = endpoint.take(record.socket)
			var adopted error
			packed, adopted = files.adopt(record)
			if err = errors.Join(err, adopted, files.intact()); err != nil {
				return err
			}
			// The preparation ends here, or it has already expired.
			if !listening() || !preparing() {
				return errJobHandoff
			}
			// A write that fails can still come out.
			published = true
			if err := printStatus(call, out, line, c.print); err != nil {
				return err
			}
			// The helper admits a client from here on.
			if err := handoff.SetDeadline(time.Now().Add(c.print)); err != nil {
				return err
			}
			_, err = io.WriteString(handoff, jobAdmit)
			return err
		},
	}
	var stderr statusOutput
	cmd := exec.CommandContext(call, "./"+probeCommand, append(args, endpoint.dir)...)
	cmd.Env = []string{}
	cmd.Stdout, cmd.Stderr = output, &stderr
	// The helper gets the read end as descriptor 3 and stops when it closes.
	// Nobody writes to it. Hold the write end until Wait returns. Descriptor 4
	// is the handoff.
	lifetime, owner, err := os.Pipe()
	if err != nil {
		return errors.Join(ErrJobRefused, err)
	}
	defer owner.Close()
	defer lifetime.Close()
	cmd.ExtraFiles = []*os.File{lifetime, peer}
	// A terminal interrupt must reach the helper once, through Cancel.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = c.stop
	// Start also refuses a context that has already ended.
	if err := files.start(cmd); err != nil {
		return errors.Join(ErrJobRefused, err)
	}
	// Only the helper may hold its end, so that its exit ends the handoff.
	peer.Close()
	err = cmd.Wait()
	switch {
	case !published:
		return ErrJobRefused
	case err == nil && output.complete() && stderr.is(""):
		return nil
	// An ended call may have interrupted the helper, so it gives no reason.
	case call.Err() == nil && cmd.ProcessState.ExitCode() == 1 && !output.failed && len(output.data) == output.urls && stderr.is(JobUnused+"\n"):
		return ErrJobUnused
	}
	return ErrJobUnconfirmed
}
