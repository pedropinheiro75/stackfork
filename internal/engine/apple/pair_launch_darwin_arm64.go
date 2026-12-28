//go:build enginevm

package apple

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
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

var (
	errPairLaunch = errors.New("invalid guest pair launch")
	errPairJobs   = errors.New("unexpected guest pair jobs")
	errPairReply  = errors.New("unexpected guest pair reply")
)

const (
	// The launcher exits on its own after 15 seconds. This also covers a
	// launcher that hangs before it starts the VM.
	pairLifetime = 20 * time.Second

	// pairVisitLimit starts with the launcher and covers the boot and both
	// visits. It leaves four seconds for the shutdown.
	pairVisitLimit = 11 * time.Second
)

// pairLaunch owns one boot of the shared guest. The gate of the single API
// trials has one relay route, so it cannot run this one.
type pairLaunch struct {
	phase          string
	owners         probe.PairDisk
	disk           statusDisk
	bundle, kernel string
	power          func() (powerState, error)
	current        func() error
	save           func(recovery.Phase) error

	// serve is set for PairHTTP and both phases of a reopen, idle for PairIdle
	// and warm for both phases with repeated reads. Every other phase has none of
	// them. Their context ends when the time for the visits is over. idle saves
	// every record itself. idle and warm leave the guest ready for a shutdown.
	serve  func(ctx context.Context, read func(ctx context.Context, i int) error) error
	idle   func(ctx context.Context, guest pairIdleGuest) error
	warm   func(ctx context.Context, guest *pairWarmGuest) error
	visits time.Duration
	life   time.Duration // only for warm, the time in which a visit may start
}

// run boots the disk once from a new private directory. It returns the
// identity of the image after a clean guest shutdown, launcher exit and
// detach.
func (l pairLaunch) run(ctx context.Context, dir string) (stored recovery.Disk, result error) {
	payload, err := l.payload()
	if err != nil {
		return recovery.Disk{}, err
	}
	defer clear(payload)
	if err := os.Mkdir(dir, 0700); err != nil {
		return recovery.Disk{}, err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(dir)) }()
	service, boot := relay.NewKey(), control.NewKey()
	defer func() {
		clear(service[:])
		clear(boot[:])
	}()
	if err := l.pack(ctx, dir, payload, service, boot); err != nil {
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

// payload returns the pair file for guest init after the same checks that the
// guest makes. On creation it contains both values, so keep it private.
func (l pairLaunch) payload() ([]byte, error) {
	switch l.phase {
	case probe.PairCreate, probe.PairResume, probe.PairHTTP, probe.PairIdle, probe.PairReopen, probe.PairReopenIdle,
		probe.PairWarm, probe.PairWarmIdle:
	default:
		return nil, errPairLaunch
	}
	warm := probe.Warms(l.phase)
	single := l.phase == probe.PairHTTP || probe.Reopens(l.phase) && !warm
	if (l.serve != nil) != single || (l.idle != nil) != (l.phase == probe.PairIdle) || (l.warm != nil) != warm {
		return nil, errPairLaunch
	}
	data, err := binary.Append(nil, binary.BigEndian, l.owners)
	if err != nil {
		return nil, err
	}
	if _, err := probe.DecodePair(l.phase, data); err != nil {
		clear(data)
		return nil, err
	}
	return data, nil
}

// routed reports whether this boot has a relay for the two projects.
func (l pairLaunch) routed() bool { return l.serve != nil || l.idle != nil || l.warm != nil }

// pack writes only verified bytes and fixed names. It never passes an
// original path to cpio or the launcher.
func (l pairLaunch) pack(ctx context.Context, dir string, payload []byte, service relay.Key, boot control.Key) error {
	program, err := pinnedFile(l.bundle, "api", guest.ApplicationSHA256)
	if err != nil {
		return err
	}
	entries, pin, err := writeImage(dir, "application", []appFile{{"api", program}, {"label", []byte("api")}}, "/api")
	if err != nil {
		return err
	}
	if pin != guest.ApplicationPin {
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
	secrets := []appFile{{"boot-key", boot[:]}, {"pair", payload}}
	if l.routed() {
		secrets = append(secrets, appFile{"relay", service[:]})
	}
	for _, file := range append(secrets, appFile{"phase", []byte(l.phase)}) {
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

// boot returns nil only after the guest reported a clean unmount and the
// launcher exited with status zero.
func (l pairLaunch) boot(ctx context.Context, dir string, service relay.Key, key control.Key) (result error) {
	ctx, cancel := context.WithTimeout(ctx, pairLifetime)
	defer cancel()
	wire, peer, err := l.socket(cancel)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, wire.boot.Retire(context.Background())) }()
	defer peer.Close()
	if err := l.current(); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, filepath.Join(dir, "launcher"), "volume", l.phase)
	// Handle a terminal interrupt here before the launcher exits.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir}
	cmd.ExtraFiles = []*os.File{peer}
	// The launcher's own 15 seconds start after this.
	began := time.Now()
	if err := cmd.Start(); err != nil {
		return err
	}
	// Only the launcher may hold the guest end. Its exit must end the link.
	peer.Close()
	// This operation lasts for the whole boot, and the session replaces only a
	// route without one. The second project never changes its route.
	outer := l.owners.Route(0)
	if l.idle != nil {
		outer = l.owners.Route(1)
	}
	if err := wire.boot.Run(ctx, outer, func(call context.Context) error {
		return l.converse(call, wire, dir, service, key, began)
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

// socket gives the launcher the only guest endpoint and admits exactly the
// two ordered routes. A host suspend closes the wire and cancels the boot.
func (l pairLaunch) socket(interrupt func()) (*powerConn, *os.File, error) {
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
	wire.boot, err = wire.host.Begin(wire, l.owners.Route(0), l.owners.Route(1))
	if err != nil {
		wire.Close()
		peer.Close()
		return nil, nil, err
	}
	return wire, peer, nil
}

// converse authenticates the guest, requires both jobs before and after the
// work of this phase and asks for shutdown. The first two phases do that work
// in the guest before it accepts the connection. The caller must still wait
// for the launcher.
func (l pairLaunch) converse(ctx context.Context, wire *powerConn, dir string, service relay.Key, key control.Key, began time.Time) error {
	var stream control.Stream = wire
	var link *relay.Projects
	if l.routed() {
		var err error
		link, err = l.owners.Open(l.phase, wire, relay.Host, service)
		if err != nil {
			return err
		}
		defer link.Close()
		stream = link
	}
	client, err := control.Connect(ctx, stream, key)
	if err != nil {
		return err
	}
	defer client.Close()
	jobs := func(ctx context.Context) error { return pairJobs(ctx, client, 2) }
	if err := jobs(ctx); err != nil {
		return err
	}
	// The guest has its keys. Remove the only other copy.
	if err := os.Remove(filepath.Join(dir, "initrd")); err != nil {
		return err
	}
	if l.idle != nil {
		visits, done := context.WithDeadline(ctx, began.Add(l.visits))
		defer done()
		if err := l.idle(visits, &pairSession{launch: l, boot: wire.boot, link: link, client: client}); err != nil {
			return err
		}
		return client.Shutdown(ctx)
	}
	if err := l.save(recovery.Ready); err != nil {
		return err
	}
	if err := l.current(); err != nil {
		return err
	}
	if l.serve != nil || l.warm != nil {
		read := func(ctx context.Context, i int) error {
			if err := jobs(ctx); err != nil {
				return err
			}
			if err := l.read(ctx, wire.boot, link, i); err != nil {
				return err
			}
			return jobs(ctx)
		}
		visits, done := context.WithDeadline(ctx, began.Add(l.visits))
		var err error
		if l.warm != nil {
			err = l.warm(visits, &pairWarmGuest{read: read, jobs: jobs, lost: link.Done(), until: began.Add(l.life)})
		} else {
			err = l.serve(visits, read)
		}
		done()
		if err != nil {
			return err
		}
	}
	if err := jobs(ctx); err != nil {
		return err
	}
	if err := l.save(recovery.Stopped); err != nil {
		return err
	}
	return client.Shutdown(ctx)
}

// pairRunning returns the number of running jobs in one authenticated status.
// Guest init checks the executable of each of them on every request.
func pairRunning(ctx context.Context, client *control.Client) (uint32, error) {
	status, err := client.Status(ctx)
	if err != nil {
		return 0, err
	}
	if status.MemoryBytes == 0 || status.MemoryBytes > 512<<20 {
		return 0, errPairJobs
	}
	return status.Running, nil
}

// pairJobs requires exactly this number of running jobs.
func pairJobs(ctx context.Context, client *control.Client, want uint32) error {
	running, err := pairRunning(ctx, client)
	if err != nil {
		return err
	}
	if running != want {
		return errPairJobs
	}
	return nil
}

// read uses one relay turn of one project. Only a boot with repeated reads has
// more than one turn for each. The guest answers with the
// value from the disk and a fresh challenge. Only its digest is known here.
func (l pairLaunch) read(ctx context.Context, boot *session.Boot, link *relay.Projects, i int) error {
	route := l.owners.Route(i)
	return boot.Run(ctx, route, func(call context.Context) error {
		token := newTrialToken()
		body, err := link.Call(call, route, []byte(token))
		if err != nil {
			return err
		}
		defer clear(body)
		if !pairedValue(body, token, l.owners[i].Proof) {
			return errPairReply
		}
		return call.Err()
	})
}

// pairedValue requires the API label, this challenge and a 32-byte value with
// this digest.
func pairedValue(body []byte, token string, digest [32]byte) bool {
	prefix := "api:" + token + ":"
	return len(body) == len(prefix)+32 && string(body[:len(prefix)]) == prefix && sha256.Sum256(body[len(prefix):]) == digest
}
