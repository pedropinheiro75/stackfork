//go:build enginevm

package apple

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/delivery"
	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/grant"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

type trialBoot struct {
	dir     string
	disk    *cycleDisk
	session bool
	launch  probe.Launch
	control control.Key
	service relay.Key
	files   delivery.Keys
}

// Assemble only fixed entries in a new private directory. The executable,
// kernel and image come from the bytes we checked, never the original paths.
func (b *trialBoot) pack(ctx context.Context, bundle, kernel string, start recovery.Record) error {
	b.launch = probe.Launch{
		Version: 1, Mode: probe.Normal, Budget: fixtureBudget(),
		Primary: relay.Route{Project: start.Project, Generation: start.Generation, Service: 1},
		File:    grant.Scope{Project: start.Project, Generation: start.Generation, Job: 1},
	}
	b.control = control.NewKey()
	b.files = delivery.NewKeys()
	rand.Read(b.service[:])
	data, err := binary.Append(b.service[:], binary.BigEndian, b.launch)
	if err != nil {
		return err
	}
	defer clear(data)
	if _, err := probe.Admit(data[len(b.service):]); err != nil {
		return err
	}
	api, err := pinnedFile(bundle, "api", guest.ApplicationSHA256)
	if err != nil {
		return err
	}
	entries, pin, err := writeImage(b.dir, "application", []appFile{{"api", api}, {"label", []byte("api")}}, "/api")
	if err != nil || pin != guest.ApplicationPin {
		return errBootFile
	}
	sample, err := writeSample(b.dir)
	if err != nil {
		return err
	}
	entries = append(entries, sample...)
	write := func(name string, body []byte, mode os.FileMode) error {
		if name != "launcher" {
			entries = append(entries, name)
		}
		return os.WriteFile(filepath.Join(b.dir, name), body, mode)
	}
	for name, pin := range map[string]string{"launcher": launcherPin, "init": initPin} {
		body, err := pinnedFile(bundle, name, pin)
		if err != nil {
			return err
		}
		if err := write(name, body, 0700); err != nil {
			return err
		}
	}
	if b.disk != nil {
		if err := b.disk.attach(ctx, b.dir, start); err != nil {
			return err
		}
		phase := b.disk.phase
		if b.session && phase != probe.CycleContinue {
			if phase != probe.CycleWarm {
				return recovery.ErrInvalid
			}
			phase = probe.CycleSession
		}
		if err := write("phase", []byte(phase), 0600); err != nil {
			return err
		}
		if err := write("checkout", b.disk.owner[:], 0600); err != nil {
			return err
		}
	}
	for name, pin := range kernelFiles(b.disk != nil) {
		if err := stageKernel(kernel, b.dir, name, pin); err != nil {
			return err
		}
		if name != "Image" {
			entries = append(entries, name)
		}
	}
	keys := map[string][]byte{"boot-key": b.control[:], "file-keys": b.files[:], "relay": data}
	for name, body := range keys {
		if err := write(name, body, 0600); err != nil {
			return err
		}
	}
	archive, err := os.OpenFile(filepath.Join(b.dir, "initrd"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	pack := exec.CommandContext(ctx, "/usr/bin/cpio", "-o", "-H", "newc")
	pack.Dir = b.dir
	pack.Env = []string{}
	pack.Stdin = strings.NewReader(strings.Join(entries, "\n") + "\n")
	pack.Stdout = archive
	if err := errors.Join(pack.Run(), archive.Close()); err != nil {
		return err
	}
	for name := range keys {
		if err := os.Remove(filepath.Join(b.dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// The Swift launcher is the only process to inherit the guest endpoint.
func (b *trialBoot) socket(g *wake.Gate) (*powerConn, *os.File, error) {
	initial, err := macPower()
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
	wire := &powerConn{Conn: conn, host: &session.Host{}, initial: initial, sample: macPower, interrupt: g.Interrupt}
	wire.boot, err = wire.host.Begin(wire, b.launch.Primary)
	if err != nil {
		wire.Close()
		peer.Close()
		return nil, nil, err
	}
	return wire, peer, nil
}

// Offer only the public marker, after checking the actual reservation again.
func (b *trialBoot) connect(ctx context.Context, wire *powerConn, s *recovery.Store, start recovery.Record, g *wake.Gate, p *wake.Process) error {
	err := wire.boot.Run(ctx, b.launch.Primary, func(call context.Context) error {
		return b.files.Offer(wire, b.launch.File, func() bool {
			saved, err := s.Load(start.Key)
			if err != nil || saved != start || !wire.check() || !wire.boot.Allows(b.launch.Primary) {
				return false
			}
			select {
			case <-g.Done():
				return false
			default:
				return call.Err() == nil
			}
		})
	})
	if err != nil {
		return err
	}
	if _, err := p.Connect(b.control, b.service, b.disk != nil && (b.disk.phase == probe.CycleWarm || b.disk.phase == probe.CycleContinue)); err != nil {
		return err
	}
	return os.Remove(filepath.Join(b.dir, "initrd"))
}
