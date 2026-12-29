//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// The launcher exits on its own after 15 seconds.
const jobLifetime = 20 * time.Second

var errJobUsed = errors.New("the job boot was already used")

// ServeJob prepares one diskless guest for the approved image and then lets
// one Docker client start it through a new socket in endpoint. It writes the
// socket's URL to out only after it has checked every file and packed the
// boot. It first sends the identities of its files through handoff, and accepts
// no client before the caller has confirmed them. The guest starts only for an
// accepted client, and at most once.
//
// A nil error means that the client's socket accepted the complete result, the
// guest and its launcher ended cleanly, and the boot files and the endpoint are
// gone. After any other error the outcome is unknown. dockerapi.ErrWithdrawn
// means that no client came and no guest started.
func ServeJob(ctx context.Context, bundle, kernel, endpoint string, out io.Writer, handoff net.Conn) error {
	return serveBoot(ctx, bundle, endpoint, out, handoff, nil, func(ctx context.Context, files *jobDir) (*jobBoot, error) {
		return packJob(ctx, files, kernel, writeJobImage)
	})
}

// serveBoot does the work of ServeJob for the image that pack puts in the boot.
// newJob admits the matching client.
func serveBoot(ctx context.Context, bundle, endpoint string, out io.Writer, handoff net.Conn, newJob newDockerJob,
	pack func(ctx context.Context, files *jobDir) (*jobBoot, error)) (result error) {
	e, err := openJobEndpoint(endpoint)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, e.remove()) }()
	files, err := openJobDir(bundle)
	if err != nil {
		return err
	}
	defer files.close()
	prepare, done := context.WithTimeout(ctx, jobPrepareLimit)
	defer done()
	boot, err := pack(prepare, files)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, boot.discard()) }()
	server := jobServer{
		newJob: newJob,
		run: func(ctx context.Context) (dockerapi.Result, error) {
			result, err := boot.run(ctx)
			return dockerapi.Result(result), err
		},
		publish: func(line string) error {
			limit, done := context.WithTimeout(ctx, jobHandoffLimit)
			defer done()
			defer limitConn(limit, handoff)()
			if err := writeJobRecord(handoff, jobRecord{e.files[0].id, boot.id, boot.files}); err != nil {
				return err
			}
			if _, err := io.WriteString(out, line); err != nil {
				return err
			}
			return awaitAdmission(handoff)
		},
		admission: jobAdmission, drain: jobDrain,
	}
	return server.serve(ctx, e)
}

// jobBoot is one prepared diskless VM for one run of the approved image.
type jobBoot struct {
	*jobDir
	pin      string // The digest of the image. The exchange with the guest covers it.
	key      probe.JobKey
	control  control.Key
	starts   atomic.Int32
	launched chan struct{} // Closes once the launcher runs.
	cmd      *exec.Cmd     // Read it only after launched closes.
}

// imageFiles writes an image into the held boot directory and returns the bytes
// for the archive. The names are digests, so it also checks what it reads back.
func imageFiles(boot *jobDir, write func(dir string) ([]string, error)) ([]appFile, error) {
	var names []string
	if err := boot.within(func() (err error) {
		names, err = write(".")
		return err
	}); err != nil {
		return nil, err
	}
	entries := []appFile{{name: names[0] + "/"}}
	if _, err := boot.keep(names[0]); err != nil {
		return nil, err
	}
	for _, name := range names[1:] {
		file, err := boot.keep(name)
		if err != nil {
			return nil, err
		}
		body, err := io.ReadAll(io.LimitReader(file, probeFileLimit))
		if err != nil || digest(body) != filepath.Base(name) {
			return nil, errBootFile
		}
		entries = append(entries, appFile{name, body})
	}
	return entries, nil
}

func writeJobImage(boot *jobDir, program []byte) ([]appFile, error) {
	return imageFiles(boot, func(dir string) ([]string, error) {
		names, pin, err := writeImage(dir, "application", []appFile{{"job", program}}, "/job")
		if err == nil && pin != guest.JobPin {
			err = errBootFile
		}
		return names, err
	})
}

// packJob packs the approved test job, which is a file of the bundle.
func packJob(ctx context.Context, bundle *jobDir, kernel string, image func(boot *jobDir, program []byte) ([]appFile, error)) (*jobBoot, error) {
	return packBoot(ctx, bundle, kernel, "job", guest.JobPin, func(boot *jobDir) ([]appFile, error) {
		program, err := readPinned(ctx, bundle.dir, "job", guest.JobSHA256, probeFileLimit)
		if err != nil {
			return nil, err
		}
		return image(boot, program)
	})
}

// copyPinned copies one source file and then checks what it copied.
func copyPinned(ctx context.Context, folder, name, pin string, limit int64, dst io.Writer) error {
	hash := sha256.New()
	if err := copySource(ctx, bootSource(folder, name, limit), io.MultiWriter(dst, hash)); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != pin {
		return errBootFile
	}
	return nil
}

func readPinned(ctx context.Context, folder, name, pin string, limit int64) ([]byte, error) {
	var body bytes.Buffer
	if err := copyPinned(ctx, folder, name, pin, limit, &body); err != nil {
		return nil, err
	}
	return body.Bytes(), nil
}

// packBoot does the slow work in a new private directory of the bundle. Only
// verified bytes get there or into the boot archive, and always from the read
// that verified them. No other program sees a source path or fills a file. The
// name selects the program in the guest, and image returns the files of pin.
func packBoot(ctx context.Context, bundle *jobDir, kernel, name, pin string, image func(boot *jobDir) ([]appFile, error)) (_ *jobBoot, err error) {
	if !filepath.IsAbs(kernel) || filepath.Clean(kernel) != kernel {
		return nil, errBootFile
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := bundle.root.Mkdir(jobBootName, 0700); err != nil {
		return nil, err
	}
	dir, err := bundle.child(jobBootName)
	if err != nil {
		return nil, err
	}
	b := &jobBoot{jobDir: dir, pin: pin, key: probe.NewJobKey(), control: control.NewKey(), launched: make(chan struct{})}
	defer func() {
		if err != nil {
			err = errors.Join(err, b.discard())
		}
	}()
	entries, err := image(dir)
	if err != nil {
		return nil, err
	}
	sample, err := imageFiles(dir, writeSample)
	if err != nil {
		return nil, err
	}
	entries = append(entries, sample...)
	for name, pin := range kernelFiles(false) {
		if name == "Image" {
			err = dir.write(name, 0600, func(w io.Writer) error { return copyPinned(ctx, kernel, name, pin, probeFileLimit, w) })
		} else {
			var module []byte
			module, err = readPinned(ctx, kernel, name, pin, probeFileLimit)
			entries = append(entries, appFile{name, module})
		}
		if err != nil {
			return nil, err
		}
	}
	if err := dir.write("launcher", 0700, func(w io.Writer) error {
		return copyPinned(ctx, bundle.dir, "launcher", launcherPin, probeFileLimit, w)
	}); err != nil {
		return nil, err
	}
	init, err := readPinned(ctx, bundle.dir, "init", initPin, probeFileLimit)
	if err != nil {
		return nil, err
	}
	entries = append(entries, appFile{"boot-key", b.control[:]}, appFile{name + "-key", b.key[:]}, appFile{"init", init})
	if err := dir.write("initrd", 0600, func(w io.Writer) error { return writeArchive(ctx, w, entries) }); err != nil {
		return nil, err
	}
	return b, nil
}

func bootSource(folder, name string, limit int64) copyOpener {
	return boundedSource(limit, func() (*os.File, error) {
		return openBounded(filepath.Join(folder, name), false, limit)
	})
}

// boundedSource takes the expected size from the open file. The file can grow
// after the checks of open, so this size must be within the limit too.
// copySource reads at most one byte more, and refuses a file that grows later.
func boundedSource(limit int64, open func() (*os.File, error)) copyOpener {
	return func() (*os.File, int64, error) {
		file, err := open()
		if err != nil {
			return nil, 0, errBootFile
		}
		info, err := file.Stat()
		if err != nil || info.Size() > limit {
			file.Close()
			return nil, 0, errBootFile
		}
		return file, info.Size(), nil
	}
}

// writeArchive writes the "newc" cpio format of a Linux initramfs. A name that
// ends with a slash is a directory. Only the program init is executable. The
// bytes come from memory, so no file can change between its check and its use.
func writeArchive(ctx context.Context, w io.Writer, entries []appFile) error {
	padding := func(n int) string { return "\x00\x00\x00"[:-n&3] }
	for i, entry := range append(slices.Clip(entries), appFile{name: "TRAILER!!!"}) {
		if err := ctx.Err(); err != nil {
			return err
		}
		name, dir := strings.CutSuffix(entry.name, "/")
		mode, links := syscall.S_IFREG|0600, 1
		switch {
		case dir:
			mode, links = syscall.S_IFDIR|0700, 2
		case name == "init":
			mode |= 0100
		}
		// Inode, mode, owner, group, links, time, size, two pairs of device
		// numbers, the length of the name with its end, and an unused checksum.
		header := "070701"
		for _, field := range []int{i + 1, mode, 0, 0, links, 0, len(entry.body), 0, 0, 0, 0, len(name) + 1, 0} {
			header += fmt.Sprintf("%08X", field)
		}
		header += name + "\x00"
		if _, err := io.WriteString(w, header+padding(len(header))); err != nil {
			return err
		}
		if _, err := w.Write(entry.body); err != nil {
			return err
		}
		if _, err := io.WriteString(w, padding(len(entry.body))); err != nil {
			return err
		}
	}
	return nil
}

// discard removes the files of a boot that never ran. A run removes its own.
func (b *jobBoot) discard() error {
	if b.starts.Add(1) != 1 {
		return nil
	}
	clear(b.key[:])
	clear(b.control[:])
	return b.remove()
}

// run boots the VM once. It returns a result only after the guest reported
// its cleanup and shut down, the launcher exited with status zero and ctx was
// still valid. The boot directory and its files must be the packed ones before
// the start and still after the end. On every path it waits for the launcher
// before it removes the boot files.
func (b *jobBoot) run(ctx context.Context) (result guest.JobResult, err error) {
	if b.starts.Add(1) != 1 {
		return guest.JobResult{}, errJobUsed
	}
	defer func() {
		if err = errors.Join(err, b.remove(), ctx.Err()); err != nil {
			result = guest.JobResult{}
		}
	}()
	call, cancel := context.WithTimeout(ctx, jobLifetime)
	defer cancel()
	conn, peer, err := jobSocket()
	if err != nil {
		return guest.JobResult{}, err
	}
	defer conn.Close()
	b.cmd = exec.CommandContext(call, "./launcher")
	b.cmd.Env = []string{"HOME=" + b.dir}
	b.cmd.ExtraFiles = []*os.File{peer}
	// Handle a terminal interrupt here before the launcher exits.
	b.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err = b.start(b.cmd)
	// Only the launcher may hold the guest end. Its exit must end the wire.
	peer.Close()
	if err != nil {
		return guest.JobResult{}, err
	}
	close(b.launched)
	result, err = b.converse(call, conn)
	if err != nil {
		cancel()
	}
	// The launcher finds the kernel and the archive by path after its start.
	return result, errors.Join(err, b.cmd.Wait(), b.verify())
}

func (b *jobBoot) converse(ctx context.Context, conn net.Conn) (guest.JobResult, error) {
	result, err := probe.RequestJob(ctx, conn, &b.key, b.pin)
	if err != nil {
		return guest.JobResult{}, err
	}
	client, err := control.Connect(ctx, conn, b.control)
	if err != nil {
		return guest.JobResult{}, err
	}
	defer client.Close()
	status, err := client.Status(ctx)
	if err != nil {
		return guest.JobResult{}, err
	}
	if status.Running != 0 || status.MemoryBytes == 0 || status.MemoryBytes > 512<<20 {
		return guest.JobResult{}, errors.New("unexpected guest state after the job")
	}
	return result, client.Shutdown(ctx)
}
