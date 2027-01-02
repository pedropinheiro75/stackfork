// This disposable init accepts a single connection from the host. It does
// not accept host commands or attach an external network.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/delivery"
	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

const afVsock = 40

// Reserve the original thread for PID 1. Network and mount setup must
// run on disposable threads. Go can park the original one indefinitely.
func init() {
	if os.Getpid() == 1 && len(os.Args) == 1 {
		runtime.LockOSThread()
	}
}

func main() {
	if len(os.Args) > 3 && os.Args[1] == "pg-session-child" {
		sessionChild(os.Args[2], os.Args[3:])
		return
	}
	if len(os.Args) >= 3 && os.Args[1] == "bootstrap" {
		mode, prior, ok := bootstrapArgs(os.Args[2:])
		if !ok {
			panic("invalid bootstrap arguments")
		}
		bootstrap(mode, prior)
		panic("exec returned")
	}
	if len(os.Args) == 3 && os.Args[1] == "fixture" {
		fixture(os.Args[2])
		return
	}
	if os.Getpid() != 1 || len(os.Args) != 1 {
		panic("guest init only")
	}
	check(os.MkdirAll("/dev", 0755))
	check(syscall.Mount("devtmpfs", "/dev", "devtmpfs", 0, ""))
	con, e := os.OpenFile("/dev/console", os.O_RDWR, 0)
	check(e)
	os.Stdout = con
	os.Stderr = con
	defer func() {
		if e := recover(); e != nil {
			fmt.Println("FAILED", e)
		}
		time.Sleep(200 * time.Millisecond)
		syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
		select {}
	}()
	modules := []string{"overlay", "virtio-rng", "vsock", "vmw_vsock_virtio_transport_common", "vmw_vsock_virtio_transport"}
	phase, err := os.ReadFile("/phase")
	// The extended responder uses the same disk and shutdown checks.
	session := string(phase) == probe.CycleSession
	if session {
		phase = []byte(probe.CycleWarm)
	}
	if err == nil {
		modules = append(modules, "crc16", "mbcache", "jbd2", "crc32c_generic", "quota_tree", "quota_v2", "ext4", "virtio_blk")
	} else if !os.IsNotExist(err) {
		check(err)
	}
	for _, module := range modules {
		file, e := os.Open("/" + module + ".ko")
		check(e)
		var params byte
		_, _, errno := syscall.Syscall(syscall.SYS_FINIT_MODULE, file.Fd(), uintptr(unsafe.Pointer(&params)), 0)
		if errno != 0 {
			panic(errno)
		}
		file.Close()
	}
	key, e := os.ReadFile("/boot-key")
	check(e)
	if len(key) != 32 {
		panic("key length")
	}
	check(os.Remove("/boot-key"))
	for _, m := range []struct{ fs, dir string }{{"proc", "/proc"}, {"sysfs", "/sys"}, {"cgroup2", "/sys/fs/cgroup"}} {
		check(os.MkdirAll(m.dir, 0755))
		check(syscall.Mount(m.fs, m.dir, m.fs, 0, ""))
	}
	if string(phase) == "postgres-counter" {
		exerciseCounter(control.Key(key))
		return
	}
	// A boot with one of these keys runs only that one-shot job. It has no disk.
	for _, name := range []string{"job", "hello"} {
		if trial, err := os.ReadFile("/" + name + "-key"); err == nil {
			exerciseJob(name, trial, control.Key(key))
			return
		} else if !os.IsNotExist(err) {
			check(err)
		}
	}
	switch string(phase) {
	case "postgres-create", "postgres-foreign", "postgres-reopen":
		exercisePostgresDisk(string(phase))
		return
	case "status:create", "status:resume", "status:restore":
		exerciseStatus(string(phase), control.Key(key))
		return
	}
	var app *service
	var launch probe.Launch
	var relayKey [32]byte
	var projects *projectStore
	readWake := probe.ReadWake(string(phase))
	serial := probe.SerialReads(string(phase))
	retry := string(phase) == probe.RetryPhase
	interruptWake := string(phase) == "checkout-fail" || retry
	sharedDisk := string(phase) == "checkout-shared" || interruptWake
	checkout := string(phase) == probe.CycleCreate || readWake || sharedDisk || string(phase) == "checkout-interrupt" || string(phase) == "checkout-recover" || serial
	var savedValue os.FileInfo
	var advanceDisk func()
	pairedHTTP := probe.PairRoutes(string(phase))
	paired := string(phase) == probe.PairCreate || string(phase) == probe.PairResume || pairedHTTP
	var owners probe.PairDisk
	if paired {
		owners = pairDisk(string(phase))
		if pairedHTTP {
			input, err := os.ReadFile("/relay")
			check(err)
			check(os.Remove("/relay"))
			copy(relayKey[:], input)
			if len(input) != len(relayKey) || relayKey == ([32]byte{}) {
				panic("bad paired relay key")
			}
			clear(input)
		}
	} else if len(phase) != 0 && !checkout {
		exerciseDisk(string(phase))
		projects = recoverProjects(string(phase))
	} else {
		input, err := os.ReadFile("/relay")
		if err == nil {
			check(os.Remove("/relay"))
			if len(input) < len(relayKey) {
				panic("incomplete relay key")
			}
			copy(relayKey[:], input)
			launch, err = probe.Admit(input[len(relayKey):])
			clear(input)
			check(err)
			if relayKey == ([32]byte{}) {
				panic("missing relay key")
			}
		} else if !os.IsNotExist(err) {
			check(err)
		}
		if checkout {
			wantMode := probe.Normal
			if sharedDisk {
				wantMode = probe.SharedWake
			}
			if err != nil || launch.Mode != wantMode {
				panic("expected a checkout launch")
			}
			advanceDisk = checkoutDisk(string(phase), launch.Primary.Generation)
			if readWake {
				savedValue, e = os.Lstat("/volumes/a/value")
				check(e)
			}
		}
		app = exerciseDiscovery(err == nil, launch, serial)
		if readWake || sharedDisk {
			app.readWake = true
			continued := string(phase) == probe.CycleContinue
			app.warm = string(phase) == probe.CycleWarm || continued
			app.session = session || continued
		}
	}
	var application guest.Application
	if paired || (app != nil && app.job != nil) {
		application, e = guest.LoadApplication(context.Background(), os.DirFS("/application"), "/")
		check(e)
		check(os.RemoveAll("/application"))
	}
	supervisor, e := guest.New(verifiedSample(), application)
	check(e)
	var c *os.File
	var request func(func([]byte) error) error
	if len(phase) == 0 || checkout {
		data, err := os.ReadFile("/file-keys")
		check(err)
		check(os.Remove("/file-keys"))
		var keys delivery.Keys
		if len(data) != len(keys) {
			panic("invalid delivery keys")
		}
		copy(keys[:], data)
		clear(data)
		request = func(install func([]byte) error) error {
			if c != nil {
				panic("repeated file request")
			}
			c = acceptHost()
			scope := delivery.ControlScope()
			if app != nil {
				scope = launch.File
			}
			return keys.Request(c, scope, install)
		}
	}
	budget := guest.Budget{CPU: 500, Memory: 64 << 20, Tasks: 32}
	if app != nil {
		budget = launch.Budget
	}
	var job *apiSlots
	if app != nil {
		job = app.job
	}
	var loseAPI chan struct{}
	if marker, err := os.ReadFile("/lose-api"); err == nil {
		if job == nil || app.mode != probe.Normal || string(marker) != "\x01" {
			panic("invalid API loss scenario")
		}
		check(os.Remove("/lose-api"))
		loseAPI = make(chan struct{}, 1)
	} else if !os.IsNotExist(err) {
		check(err)
	}
	var peer chan *guest.Probe
	if app != nil && app.mode == probe.SharedWake {
		peer = app.first.peer
		if peer == nil {
			panic("missing peer channel")
		}
	}
	var companion, forced *guest.Child
	var restart func() *guest.Child
	var jobs [2]pairedJob
	var reads *pairedReads
	target := probe.WakeTarget(string(phase))
	if paired {
		jobs = exercisePair(supervisor, budget, owners, string(phase))
		if probe.Warms(string(phase)) {
			reads = newPairedReads(owners, jobs)
		}
		companion, forced = jobs[0].child, jobs[1].child
		if target >= 0 {
			companion, forced = jobs[1-target].child, jobs[target].child
		}
	} else {
		companion, forced, restart = exercise(supervisor, budget, string(phase), projects, request, job, peer)
	}
	if c == nil {
		c = acceptHost()
	}
	var transitions chan *transition
	var stream control.Stream = c
	var respond func(context.Context) error
	if pairedHTTP {
		if target >= 0 {
			transitions = make(chan *transition)
		}
		link, err := owners.Open(string(phase), c, relay.Guest, relayKey)
		clear(relayKey[:])
		check(err)
		stream = link
		respond = func(ctx context.Context) error {
			if target >= 0 {
				return servePairWake(ctx, link, owners, &jobs, target, transitions)
			}
			if reads != nil {
				return servePairedReads(ctx, link, owners, jobs)
			}
			if string(phase) == probe.PairHTTP || string(phase) == probe.PairVerify || probe.Reopens(string(phase)) {
				return servePaired(ctx, link, owners, jobs)
			}
			return serveConcurrent(ctx, link, owners, jobs, probe.Withdrawn(string(phase)))
		}
	} else if app != nil {
		route := launch.Primary
		if probe.Shared(app.mode) {
			first := launch.Peer
			open := relay.OpenProjects
			if app.mode == probe.SharedWake {
				open = relay.OpenProjectCycle
				if retry {
					open = relay.OpenProjectRetry
				}
				transitions = make(chan *transition)
			} else if probe.Series(app.mode) {
				open = relay.OpenProjectSeries
			}
			link, err := open(c, relay.Guest, first, route, relayKey)
			clear(relayKey[:])
			check(err)
			stream = link
			respond = func(ctx context.Context) error {
				if transitions != nil {
					return app.cycle(ctx, link, launch, transitions, string(phase))
				}
				return app.respondProjects(ctx, link, first, route)
			}
		} else {
			open := relay.Open
			if app.restored {
				open = relay.OpenSeries
			}
			link, err := open(c, relay.Guest, route, relayKey)
			clear(relayKey[:])
			check(err)
			stream = link
			respond = func(ctx context.Context) error { return app.respond(ctx, link, route) }
		}
	}
	// The control stream is serial. Only the supervisor can observe a
	// live PID and count without racing the kill, reap or replacement.
	status := make(chan chan control.Status)
	result := make(chan error, 1)
	go func() {
		var replies chan error
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		err := control.Serve(ctx, stream, control.Key(key), func() control.Status {
			// The first status request authenticated the control peer.
			if respond != nil && replies == nil {
				replies = make(chan error, 1)
				go func() {
					err := respond(ctx)
					if err == nil && loseAPI != nil {
						loseAPI <- struct{}{}
					}
					replies <- err
				}()
			}
			// Once the second reply leaves, the next status must prove
			// that the guest has read the third response's prefix.
			if app != nil && app.pause != nil && app.pause.awaitPrefix.Load() {
				select {
				case <-app.pause.read:
				case <-time.After(time.Second):
					return control.Status{}
				}
			}
			reply := make(chan control.Status)
			status <- reply
			return <-reply
		})
		cancel()
		if respond != nil {
			if replies == nil {
				err = relay.ErrProtocol
			} else if replyErr := <-replies; replyErr != nil {
				err = relay.ErrProtocol
			}
		}
		result <- err
	}()
	// Pin the original peer namespace through both attempts. PID reuse
	// alone cannot satisfy the peer identity check.
	var peerNS os.FileInfo
	if retry || target >= 0 {
		f, err := os.Open(userNS(companion))
		check(err)
		defer f.Close()
		peerNS, e = f.Stat()
		check(e)
	}
	var previousNS *os.File
	var cycle *pairCycle
	if target >= 0 {
		cycle = newPairCycle(target, owners, &jobs)
	}
	apiRunning := job != nil || paired
	peerRunning := peer != nil || paired
	var retired *transition
	for {
		select {
		case reply := <-status:
			if peerRunning && !apiExecutable(companion.PID) {
				panic("missing peer at status")
			}
			if peerRunning && peerNS != nil {
				current, err := os.Stat(userNS(companion))
				check(err)
				if !os.SameFile(peerNS, current) {
					panic("peer changed during retry")
				}
			}
			if apiRunning && !apiExecutable(forced.PID) {
				panic("missing API at status")
			}
			var info syscall.Sysinfo_t
			check(syscall.Sysinfo(&info))
			reply <- control.Status{
				Running:     uint32(supervisor.Running()),
				MemoryBytes: (info.Totalram - info.Freeram) * uint64(info.Unit),
			}
			// Require a sample after cleanup before acknowledging sleep
			// or stop, even when the host and guest run at different speeds.
			if retired != nil {
				retired.sampled = true
				close(retired.done)
				retired = nil
			}
		case change := <-transitions:
			if cycle != nil {
				if change.wake {
					forced = cycle.wake(supervisor, budget)
					apiRunning = true
					close(change.done)
				} else {
					cycle.retire(supervisor)
					apiRunning = false
					retired = change
				}
			} else if change.peer {
				if !peerRunning || apiRunning || supervisor.Running() != 1 || !apiExecutable(companion.PID) {
					panic("unexpected peer stop")
				}
				signalAndReap(supervisor, companion, syscall.SIGKILL)
				if companion.Status.Signal() != syscall.SIGKILL {
					panic("unexpected peer exit")
				}
				peerRunning = false
				close(change.done)
			} else if change.wake {
				if supervisor.Running() != 1 {
					panic("unexpected wake")
				}
				old := forced
				if sharedDisk {
					advanceDisk()
				}
				forced = restart()
				// Only the persistent volume keeps its owner across launches.
				sameOwner := forced.UID == old.UID
				if forced.PID == old.PID || sameOwner != sharedDisk || !apiExecutable(forced.PID) {
					panic("invalid replacement API")
				}
				if sharedDisk {
					original, err := previousNS.Stat()
					check(err)
					replacement, err := os.Stat(userNS(forced))
					check(err)
					check(previousNS.Close())
					previousNS = nil
					if os.SameFile(original, replacement) {
						panic("reused API namespace")
					}
					assertLease(supervisor, budget)
				}
				assertPeers(companion, forced)
				if interruptWake {
					interruptWake = false
					if retry {
						previousNS, e = os.Open(userNS(forced))
						check(e)
					}
					retireAPI(supervisor, forced, job, true)
					change.interrupted = true
				} else {
					apiRunning = true
				}
				close(change.done)
			} else {
				resumed := sharedDisk && savedValue != nil
				if sharedDisk && !resumed {
					// Keep the namespace alive across reap so its inode cannot
					// be reassigned before the comparison. The fd is close-on-exec.
					previousNS, e = os.Open(userNS(forced))
					check(e)
					savedValue, e = os.Lstat("/volumes/a/value")
					check(e)
				}
				retireAPI(supervisor, forced, job, resumed)
				apiRunning = false
				retired = change
			}
		case <-loseAPI:
			killAPI(supervisor, forced)
			apiRunning = false
		case <-supervisor.Changed():
			before := supervisor.Running()
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_, err := supervisor.Reap(ctx)
			cancel()
			check(err)
			if (paired || job != nil) && supervisor.Running() != before {
				panic("unexpected job exit")
			}
		case err := <-result:
			if string(phase) == "interrupt" || string(phase) == "checkout-interrupt" {
				if !errors.Is(err, io.EOF) {
					panic("expected disconnect")
				}
				fmt.Println("GUEST_INTERRUPT")
				time.Sleep(time.Minute)
				panic("forced stop timed out")
			}
			if projects != nil {
				projects.stop()
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			check(supervisor.Shutdown(ctx, 100*time.Millisecond))
			if paired {
				if cycle != nil {
					cycle.verify()
				}
				if reads != nil {
					reads.verify()
				}
				if companion.Status.Signal() != syscall.SIGKILL {
					panic("unexpected paired API exit")
				}
			} else if peer != nil {
				if peerRunning || companion.Status.Signal() != syscall.SIGKILL {
					panic("peer survived explicit stop")
				}
			} else if !companion.Status.Exited() || companion.Status.ExitStatus() != 23 {
				panic("incorrect companion status")
			}
			if forced.Status.Signal() != syscall.SIGKILL {
				panic("incorrect shutdown status")
			}
			assertEmpty()
			if readWake || sharedDisk {
				current, err := os.Lstat("/volumes/a/value")
				check(err)
				// The API checks the bytes. Guest init checks metadata only.
				if !os.SameFile(savedValue, current) || current.Size() != 32 || savedValue.ModTime() != current.ModTime() ||
					savedValue.Sys().(*syscall.Stat_t).Ctim != current.Sys().(*syscall.Stat_t).Ctim {
					panic("wake replaced the saved value")
				}
				if _, err := os.Lstat("/volumes/a/pending"); !os.IsNotExist(err) {
					panic("wake staged a write")
				}
			}
			if len(phase) != 0 {
				check(syscall.Unmount("/volumes", 0))
			}
			if errors.Is(err, io.EOF) {
				fmt.Println("GUEST_DISCONNECTED")
				return
			}
			check(err)
			if len(phase) != 0 {
				fmt.Println("GUEST_VOLUME_" + string(phase))
			} else {
				fmt.Println("GUEST_SHUTDOWN")
			}
			return
		}
	}
}

func acceptHost() *os.File {
	fd, e := syscall.Socket(afVsock, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	check(e)
	defer syscall.Close(fd)
	addr := struct {
		Family, Reserved uint16
		Port, CID, Zero  uint32
	}{Family: afVsock, Port: 7251, CID: 0xffffffff}
	_, _, errno := syscall.Syscall(syscall.SYS_BIND, uintptr(fd), uintptr(unsafe.Pointer(&addr)), unsafe.Sizeof(addr))
	if errno != 0 {
		panic(errno)
	}
	check(syscall.Listen(fd, 1))
	fmt.Println("GUEST_LISTENING")
	peer := addr
	size := uint32(unsafe.Sizeof(peer))
	var conn uintptr
	for {
		conn, _, errno = syscall.Syscall6(syscall.SYS_ACCEPT4, uintptr(fd), uintptr(unsafe.Pointer(&peer)), uintptr(unsafe.Pointer(&size)), syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC, 0, 0)
		if errno != syscall.EINTR {
			break
		}
	}
	if errno != 0 {
		panic(errno)
	}
	if size != uint32(unsafe.Sizeof(peer)) || peer.Family != afVsock || peer.CID != 2 {
		syscall.Close(int(conn))
		panic("unexpected peer")
	}
	c := os.NewFile(conn, "vsock")
	fmt.Println("GUEST_ACCEPTED")
	return c
}
