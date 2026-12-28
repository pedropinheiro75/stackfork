//go:build enginevm

package apple

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
)

var errStatusJob = errors.New("unexpected build status job")

// The launcher exits on its own after 15 seconds. This also covers a
// launcher that hangs before it starts the VM.
const statusLifetime = 20 * time.Second

// statusLaunch owns one boot of the status program. The API launch gate
// expects two jobs and its own relay route, so it cannot run this one.
type statusLaunch struct {
	session        statusSession
	disk           statusDisk
	bundle, kernel string
	power          func() (powerState, error)
	current        func() error
	save           func(recovery.Phase) error

	// burst is set for the restore phase and for no other one.
	burst *statusBurst
}

// run boots the disk once from a new private directory. It returns the
// identity of the image after a clean guest shutdown, launcher exit and
// detach. During creation any error leaves the outcome of the write unknown.
func (l statusLaunch) run(ctx context.Context, dir string) (stored recovery.Disk, result error) {
	if err := os.Mkdir(dir, 0700); err != nil {
		return recovery.Disk{}, err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(dir)) }()
	service, boot := relay.NewKey(), control.NewKey()
	defer func() {
		clear(service[:])
		clear(boot[:])
	}()
	if err := l.pack(ctx, dir, service, boot); err != nil {
		return recovery.Disk{}, err
	}
	if err := l.disk.attach(ctx, dir); err != nil {
		return recovery.Disk{}, err
	}
	if err := l.boot(ctx, dir, service, boot); err != nil {
		return recovery.Disk{}, err
	}
	return l.disk.freeze(ctx, dir)
}

// pack writes only verified bytes and fixed names. It never passes an
// original path to cpio or the launcher.
func (l statusLaunch) pack(ctx context.Context, dir string, service relay.Key, boot control.Key) error {
	program, err := pinnedFile(l.bundle, "status", guest.StatusSHA256)
	if err != nil {
		return err
	}
	entries, pin, err := writeImage(dir, "application", []appFile{{"status", program}, {"label", []byte("status")}}, "/status")
	if err != nil {
		return err
	}
	if pin != guest.StatusPin {
		return errBootFile
	}
	sample, err := writeSample(dir)
	if err != nil {
		return err
	}
	entries = append(entries, sample...)
	for name, pin := range map[string]string{"launcher": launcherPin, "init": initPin} {
		body, err := pinnedFile(l.bundle, name, pin)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, name), body, 0700); err != nil {
			return err
		}
	}
	for name, pin := range kernelFiles(true) {
		if err := stageKernel(l.kernel, dir, name, pin); err != nil {
			return err
		}
		if name != "Image" {
			entries = append(entries, name)
		}
	}
	payload, err := l.session.payload(service)
	if err != nil {
		return err
	}
	defer clear(payload)
	secrets := []appFile{{"boot-key", boot[:]}, {"status-trial", payload}}
	for _, file := range append(secrets, appFile{"phase", []byte(l.session.phase)}) {
		if err := os.WriteFile(filepath.Join(dir, file.name), file.body, 0600); err != nil {
			return err
		}
		entries = append(entries, file.name)
	}
	entries = append(entries, "init")
	archive, err := os.OpenFile(filepath.Join(dir, "initrd"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	cpio := exec.CommandContext(ctx, "/usr/bin/cpio", "-o", "-H", "newc")
	cpio.Dir = dir
	cpio.Env = []string{}
	cpio.Stdin = strings.NewReader(strings.Join(entries, "\n") + "\n")
	cpio.Stdout = archive
	if err := errors.Join(cpio.Run(), archive.Close()); err != nil {
		return err
	}
	for _, file := range secrets {
		if err := os.Remove(filepath.Join(dir, file.name)); err != nil {
			return err
		}
	}
	return nil
}

// route matches the one that probe.OpenStatus selects for the phase. These
// generations count boots of the record. The saved journal has its own.
func (l statusLaunch) route() (relay.Route, error) {
	route := relay.Route{Project: l.session.identity(), Service: 1}
	if (l.burst != nil) != (l.session.phase == "status:restore") {
		return relay.Route{}, errStatusSession
	}
	switch l.session.phase {
	case "status:create":
		route.Generation = 1
	case "status:resume":
		route.Generation = 2
	case "status:restore":
		route.Generation = 3
	default:
		return relay.Route{}, errStatusSession
	}
	return route, nil
}

// boot returns nil only after the guest reported a clean unmount and the
// launcher exited with status zero.
func (l statusLaunch) boot(ctx context.Context, dir string, service relay.Key, key control.Key) (result error) {
	ctx, cancel := context.WithTimeout(ctx, statusLifetime)
	defer cancel()
	route, err := l.route()
	if err != nil {
		return err
	}
	wire, peer, err := l.socket(route, cancel)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, wire.boot.Retire(context.Background())) }()
	defer peer.Close()
	if err := l.current(); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "launcher"), "volume", l.session.phase)
	// Handle a terminal interrupt here before the launcher exits.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir}
	cmd.ExtraFiles = []*os.File{peer}
	if err := cmd.Start(); err != nil {
		return err
	}
	// Only the launcher may hold the guest end. Its exit must end the link.
	peer.Close()
	if err := wire.boot.Run(ctx, route, func(call context.Context) error {
		return l.converse(call, wire, dir, service, key)
	}); err != nil {
		cancel()
		return errors.Join(err, cmd.Wait())
	}
	if err := cmd.Wait(); err != nil {
		return err
	}
	// The connection is closed by now, so check for a suspend directly.
	if now, err := l.power(); err != nil || now != wire.initial {
		return errors.Join(session.ErrRetired, err)
	}
	return nil
}

// socket gives the launcher the only guest endpoint. A host suspend closes
// the wire and cancels the boot.
func (l statusLaunch) socket(route relay.Route, interrupt func()) (*powerConn, *os.File, error) {
	initial, err := l.power()
	if err != nil {
		return nil, nil, err
	}
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, err
	}
	syscall.CloseOnExec(pair[0])
	syscall.CloseOnExec(pair[1])
	own, peer := os.NewFile(uintptr(pair[0]), "host"), os.NewFile(uintptr(pair[1]), "guest")
	conn, err := net.FileConn(own)
	own.Close()
	if err != nil {
		peer.Close()
		return nil, nil, err
	}
	wire := &powerConn{Conn: conn, host: &session.Host{}, initial: initial, sample: l.power, interrupt: interrupt}
	wire.boot, err = wire.host.Begin(wire, route)
	if err != nil {
		wire.Close()
		peer.Close()
		return nil, nil, err
	}
	return wire, peer, nil
}

// converse authenticates the guest, runs the calls of this phase once and
// asks for shutdown. A burst makes those calls itself. The caller must still
// wait for the launcher.
func (l statusLaunch) converse(ctx context.Context, wire *powerConn, dir string, service relay.Key, key control.Key) error {
	// The launcher has just started, and with it the 15 seconds that it has.
	began := time.Now()
	link, err := probe.OpenStatus(l.session.phase, l.session.identity(), wire, relay.Host, service)
	if err != nil {
		return err
	}
	defer link.Close()
	client, err := control.Connect(ctx, link, key)
	if err != nil {
		return err
	}
	// Guest init checks the executable of its only job on each request.
	check := func() error {
		status, err := client.Status(ctx)
		if err != nil {
			return err
		}
		if status.Running != 1 || status.MemoryBytes == 0 || status.MemoryBytes > 512<<20 {
			return errStatusJob
		}
		return nil
	}
	if err := check(); err != nil {
		return err
	}
	// The guest has its keys. Remove the only other copy.
	if err := os.Remove(filepath.Join(dir, "initrd")); err != nil {
		return err
	}
	if err := l.save(recovery.Ready); err != nil {
		return err
	}
	if l.burst != nil {
		// It checks the source before and after each visit.
		live := &statusGuest{session: l.session, link: link, job: check, source: l.current, until: began.Add(l.burst.life)}
		if err := l.burst.serve(ctx, live); err != nil {
			return err
		}
	} else {
		if err := l.current(); err != nil {
			return err
		}
		if err := l.session.exchange(ctx, link); err != nil {
			return err
		}
	}
	if err := check(); err != nil {
		return err
	}
	if err := l.save(recovery.Stopped); err != nil {
		return err
	}
	return client.Shutdown(ctx)
}
