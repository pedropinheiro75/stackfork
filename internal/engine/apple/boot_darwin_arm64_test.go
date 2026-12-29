//go:build enginevm

package apple

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/delivery"
	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

func TestGuestControl(t *testing.T) { boot(t, false, "", "") }

func TestGuestDisconnect(t *testing.T) { boot(t, true, "", "") }

func boot(t *testing.T, disconnect bool, disk, phase string) {
	t.Helper()
	runGuest(t, disconnect, disk, phase, nil)
}

func runGuest(t *testing.T, disconnect bool, disk, phase string, gate *readiness) {
	t.Helper()
	runGuestDisk(t, disconnect, disk, phase, gate, nil)
}

type pairBoot struct {
	owners probe.PairDisk
	serve  func(context.Context, *relay.Projects, *control.Client)
	stop   func()
}

func runGuestDisk(t *testing.T, disconnect bool, disk, phase string, gate *readiness, paired *pairBoot) {
	runBoot(t, disconnect, disk, phase, gate, paired, nil)
}

func runBoot(t *testing.T, disconnect bool, disk, phase string, gate *readiness, paired *pairBoot, status *statusBoot) {
	source := bootInputs(t)
	private := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Chmod(private, 0700))
	entries := []string{"init", "boot-key"}
	if !status.admits(t.Context(), disk, phase) || status != nil && (disconnect || gate != nil || paired != nil) {
		t.Fatal("invalid status boot")
	}
	var relayKey [32]byte
	if status != nil {
		relayKey = relay.NewKey()
		entries = append(entries, status.pack(t, private, relayKey)...)
	}
	if paired != nil {
		if gate != nil || disk == "" || disconnect || paired.stop == nil {
			t.Fatal("invalid disk pair boot")
		}
		data, err := binary.Append(nil, binary.BigEndian, paired.owners)
		must(err)
		_, err = probe.DecodePair(phase, data)
		must(err)
		must(os.WriteFile(filepath.Join(private, "pair"), data, 0600))
		entries = append(entries, "pair")
		entries = append(entries, packApplication(t, private)...)
	}
	var keys delivery.Keys
	deliver := disk == "" || gate != nil
	fileKeyPath := filepath.Join(private, "file-keys")
	if deliver {
		keys = delivery.NewKeys()
		must(os.WriteFile(fileKeyPath, keys[:], 0600))
		entries = append(entries, "file-keys")
	}
	relayPath := filepath.Join(private, "relay")
	pairedHTTP := paired != nil && probe.PairRoutes(phase)
	if pairedHTTP {
		if paired.serve == nil {
			t.Fatal("missing paired HTTP check")
		}
		rand.Read(relayKey[:])
		must(os.WriteFile(relayPath, relayKey[:], 0600))
		entries = append(entries, "relay")
	} else if gate != nil {
		if probe.UsesAPI(gate.mode) {
			entries = append(entries, packApplication(t, private)...)
		}
		if gate.loseAPI {
			must(os.WriteFile(filepath.Join(private, "lose-api"), []byte{1}, 0600))
			entries = append(entries, "lose-api")
		}
		rand.Read(relayKey[:])
		launch := probe.Launch{
			Version: 1, Mode: gate.mode, Primary: relayRoute(gate.route),
			File: gate.fileScope(), Budget: gate.budget,
		}
		if gate.pair != nil {
			launch.Peer = relayRoute(gate.pair.first)
		}
		config, err := binary.Append(relayKey[:], binary.BigEndian, launch)
		must(err)
		must(os.WriteFile(relayPath, config, 0600))
		clear(config)
		entries = append(entries, "relay")
	}
	entries = append(entries, sampleImage(t, private)...)
	if disk != "" {
		if gate != nil {
			wantMode := probe.Normal
			if phase == "checkout-shared" || phase == "checkout-fail" || phase == probe.RetryPhase {
				wantMode = probe.SharedWake
			}
			if gate.mode != wantMode || gate.inventory == nil || gate.inventory.plan.Project == "" {
				t.Fatal("missing checkout identity")
			}
			marker := sha256.Sum256([]byte(gate.inventory.plan.Project))
			must(os.WriteFile(filepath.Join(private, "checkout"), marker[:], 0600))
			entries = append(entries, "checkout")
			if gate.partialWrite {
				must(os.WriteFile(filepath.Join(private, "partial-write"), []byte{1}, 0600))
				entries = append(entries, "partial-write")
			}
		}
		info, err := os.Lstat(disk)
		if err != nil || !info.Mode().IsRegular() || info.Size() != 32<<20 {
			t.Fatal("invalid temporary disk")
		}
		path := filepath.Join(private, "volume.img")
		must(os.Link(disk, path))
		if status != nil {
			defer func() { must(os.Remove(path)) }()
		}
		must(os.WriteFile(filepath.Join(private, "phase"), []byte(phase), 0600))
		entries = append(entries, "phase")
	}
	entries = append(entries, copyKernel(t, source, private, disk != "")...)
	launcher := buildGuest(t, private)
	key := control.NewKey()
	keyPath := filepath.Join(private, "boot-key")
	must(os.WriteFile(keyPath, key[:], 0600))
	ramdisk := packRamdisk(t, private, entries)
	must(os.Remove(keyPath))
	if status != nil {
		must(os.Remove(filepath.Join(private, "status-trial")))
	}
	if gate != nil || pairedHTTP {
		must(os.Remove(relayPath))
	}
	if deliver {
		must(os.Remove(fileKeyPath))
	}

	// The launcher relays the sole guest connection on inherited fd 3.
	// There is no named host socket or TCP listener.
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	must(err)
	syscall.CloseOnExec(pair[0])
	syscall.CloseOnExec(pair[1])
	own, peer := os.NewFile(uintptr(pair[0]), "host"), os.NewFile(uintptr(pair[1]), "guest")
	defer peer.Close()
	conn, err := net.FileConn(own)
	own.Close()
	must(err)
	defer conn.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	supervised := gate != nil && gate.launch != nil && gate.pair == nil
	replacing := supervised && gate.loss != nil && gate.readWake
	var cmd *exec.Cmd
	if supervised {
		cmd = exec.Command(launcher)
	} else {
		cmd = exec.CommandContext(ctx, launcher)
	}
	if disconnect {
		cmd.Args = append(cmd.Args, "disconnect")
	}
	if disk != "" {
		cmd.Args = append(cmd.Args, "volume", phase)
	}
	cmd.Dir = private
	cmd.Env = []string{"HOME=" + private}
	cmd.ExtraFiles = []*os.File{peer}
	if gate != nil {
		bound, err := gate.openSession(conn, gate.powerSample)
		must(err)
		defer bound.retire(t)
		conn = bound
		if !replacing {
			gate.request(t, ctx)
		}
		if gate.launch != nil {
			gate.checkStarting(t)
		}
		if gate.launch != nil && !supervised {
			// If the reservation expires before readiness, abort the
			// launcher. After publication, use the normal shutdown path.
			go func() {
				select {
				case <-ctx.Done():
				case <-gate.launch.gate.Done():
					select {
					case <-gate.ready:
					default:
						cancel()
					}
				}
			}()
		}
	}
	start := time.Now()
	var process *wake.Process
	if supervised {
		process, err = gate.launch.gate.Launch(ctx, gate.launch.expected, gate.connection.Load().boot, cmd)
		must(err)
		defer func() {
			cancel()
			process.Wait()
		}()
	} else {
		must(cmd.Start())
		defer func() {
			if cmd.ProcessState == nil {
				cmd.Process.Kill()
				cmd.Wait()
			}
		}()
	}
	peer.Close()
	if deliver {
		must(gate.offerFile(ctx, conn, &keys))
	}
	var stream control.Stream = conn
	var pairLink *relay.Projects
	var statusLink *relay.Link
	var client *control.Client
	if supervised {
		if !replacing {
			gate.waitPending(t, ctx)
		}
		gate.checkStarting(t)
		client, err = process.Connect(key, relayKey, gate.warmProbe)
		clear(relayKey[:])
		must(err)
	} else if status != nil {
		statusLink, err = probe.OpenStatus(phase, status.identity(), conn, relay.Host, relayKey)
		clear(relayKey[:])
		must(err)
		stream = statusLink
	} else if pairedHTTP {
		pairLink, err = paired.owners.Open(phase, conn, relay.Host, relayKey)
		clear(relayKey[:])
		must(err)
		stream = pairLink
	} else if gate != nil {
		route := relayRoute(gate.route)
		if gate.pair != nil {
			open := relay.OpenProjects
			if gate.mode == probe.SharedWake {
				open = relay.OpenProjectCycle
				if gate.retryInPlace {
					open = relay.OpenProjectRetry
				}
			} else if probe.Series(gate.mode) {
				open = relay.OpenProjectSeries
			}
			gate.pair.link, err = open(conn, relay.Host, relayRoute(gate.pair.first), route, relayKey)
			stream = gate.pair.link
		} else {
			gate.link, err = relay.Open(conn, relay.Host, route, relayKey)
			stream = gate.link
		}
		clear(relayKey[:])
		must(err)
	}
	if !supervised {
		client, err = control.Connect(ctx, stream, key)
		must(err)
	}
	defer client.Close()
	t.Logf("process start to authenticated control %s", time.Since(start))
	must(os.Remove(ramdisk))
	wantRunning := uint32(2)
	if status != nil {
		wantRunning = 1
	}
	for i := range 100 {
		s, err := client.Status(ctx)
		must(err)
		if s.Running != wantRunning || s.MemoryBytes == 0 || s.MemoryBytes > 512<<20 {
			t.Fatalf("unexpected status: %+v", s)
		}
		if i == 0 && status != nil {
			started := time.Now()
			must(status.exchange(ctx, statusLink))
			t.Logf("host verified %s replies in %s", phase, time.Since(started))
		}
		if i == 0 && pairedHTTP {
			paired.serve(ctx, pairLink, client)
			if probe.WakeTarget(phase) >= 0 {
				wantRunning = 1
			}
		}
		if i == 0 && gate != nil {
			if replacing {
				gate.checkReplacement(t)
				gate.request(t, ctx)
			}
			gate.confirm(t, ctx, client)
			if gate.mode == probe.SharedWake {
				wantRunning = 1
			}
			if gate.loseAPI {
				awaitAPILoss(t, ctx, client)
				wantRunning = 1
			}
		}
	}
	if gate != nil && gate.mode == probe.SharedWake {
		gate.stopPeer(t, ctx, client)
	}
	if gate != nil && gate.interrupted() {
		select {
		case code := <-gate.results:
			t.Fatal("partial exchange ended before shutdown", code)
		default:
		}
	}
	if gate != nil && gate.launch != nil && gate.pair == nil {
		want := uint32(2)
		if gate.warmProbe {
			want = gate.seriesRequests()
		} else {
			gate.launch.checkDispatch(t, ctx, nil)
		}
		if gate.launch.served.Load() != want {
			t.Fatal("incorrect dispatch count")
		}
		if gate.loseAPI {
			gate.inventory.checkLost(t, ctx)
		} else {
			gate.inventory.checkRunning(t, ctx, gate, client)
		}
		if gate.checkCLI != nil {
			gate.checkCLI(gate.inventory, false)
		}
		if gate.loss != nil && phase == "checkout-restore" {
			gate.loseLauncher(t, ctx, cmd, process)
			return
		}
		gate.finishLaunch(t, ctx, disconnect || phase == "checkout-recover" || phase == "checkout-restore")
		gate.inventory.checkRetired(t, ctx)
		if gate.checkCLI != nil {
			gate.checkCLI(gate.inventory, true)
		}
	}
	if gate != nil && gate.suspend {
		gate.changed.Store(true)
		// Observe the interrupted request before any control operation
		// can close the relay as a side effect of its own failure.
		if gate.connection.Load().check() {
			t.Fatal("session survived host suspend")
		}
		gate.awaitInterruption(t, ctx)
		if _, err := client.Status(ctx); err == nil {
			t.Fatal("status survived host suspend")
		}
	}
	if paired != nil {
		paired.stop()
		// In a wake cycle only the original peer remains after manual stop.
		s, err := client.Status(ctx)
		must(err)
		if s.Running != wantRunning || s.MemoryBytes == 0 {
			t.Fatal("lost paired jobs before shutdown", s)
		}
	}
	if supervised {
		mode := wake.Graceful
		if disconnect {
			mode = wake.Disconnect
		}
		must(process.Finish(ctx, mode))
		return
	}
	if disconnect || phase == "interrupt" {
		must(client.Close())
	} else {
		must(client.Shutdown(ctx))
	}
	if gate != nil && gate.interrupted() && !gate.suspend {
		gate.awaitInterruption(t, ctx)
	}
	must(cmd.Wait())
	if gate != nil && gate.suspend {
		gate.resume(t, ctx)
	}
}

func bootInputs(t *testing.T) string {
	t.Helper()
	source := os.Getenv("STACKFORK_VM_INPUTS")
	if source == "" {
		t.Fatal("set STACKFORK_VM_INPUTS to the verified kernel and module directory")
	}
	source, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

// copyKernel returns the names of the modules that belong in the ramdisk.
func copyKernel(t *testing.T, source, private string, disk bool) []string {
	t.Helper()
	var modules []string
	for name, pin := range kernelFiles(disk) {
		b, err := pinnedFile(source, name, pin)
		if err != nil {
			t.Fatalf("invalid boot input %s", name)
		}
		if err := os.WriteFile(filepath.Join(private, name), b, 0600); err != nil {
			t.Fatal(err)
		}
		if name != "Image" {
			modules = append(modules, name)
		}
	}
	return modules
}

// buildGuest compiles guest init and returns the path of the signed launcher.
func buildGuest(t *testing.T, private string) string {
	t.Helper()
	build := func(cmd *exec.Cmd) {
		t.Helper()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", cmd.Path, err, out)
		}
	}
	init := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(private, "init"), "./testdata/init")
	init.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	build(init)
	launcher := filepath.Join(private, "launcher")
	build(exec.Command("/usr/bin/swiftc", "-swift-version", "5", "testdata/launch.swift", "-o", launcher))
	build(exec.Command("/usr/bin/codesign", "--sign", "-", "--entitlements", "testdata/entitlement.plist", launcher))
	return launcher
}

func packRamdisk(t *testing.T, private string, entries []string) string {
	t.Helper()
	path := filepath.Join(private, "initrd")
	archive, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	pack := exec.Command("/usr/bin/cpio", "-o", "-H", "newc")
	pack.Dir = private
	pack.Stdin = strings.NewReader(strings.Join(entries, "\n") + "\n")
	pack.Stdout = archive
	if err := errors.Join(pack.Run(), archive.Close()); err != nil {
		t.Fatal(err)
	}
	return path
}

func (g *readiness) awaitInterruption(t *testing.T, ctx context.Context) {
	t.Helper()
	select {
	case code := <-g.results:
		if code != http.StatusBadGateway {
			t.Fatal("unexpected interrupted status", code)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
