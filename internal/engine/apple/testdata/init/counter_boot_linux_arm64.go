package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/pgtrial"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// The trusted ramdisk supplies the expected identity independently of
// both the attached disk and the reservation sent over the relay.
type counterBoot struct {
	project    [32]byte
	generation uint64
	control    [32]byte
	key        relay.Key
}

func readCounterBoot(root *os.Root, bootKey control.Key) (counterBoot, error) {
	for _, name := range []string{"job-key", "hello-key"} {
		if _, err := root.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return counterBoot{}, recovery.ErrInvalid
		}
	}
	const name = "counter-trial"
	var raw [104]byte
	defer clear(raw[:])
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(raw)) ||
		info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return counterBoot{}, recovery.ErrInvalid
	}
	f, err := root.Open(name)
	if err != nil {
		return counterBoot{}, err
	}
	_, err = io.ReadFull(f, raw[:])
	if err = errors.Join(err, f.Close(), root.Remove(name)); err != nil {
		return counterBoot{}, err
	}
	b := counterBoot{
		project: [32]byte(raw[:32]), generation: binary.BigEndian.Uint64(raw[32:40]),
		control: [32]byte(raw[40:72]), key: relay.Key(raw[72:]),
	}
	if b.project == [32]byte{} || b.generation < 2 || b.control == [32]byte{} ||
		b.key == (relay.Key{}) || b.key == relay.Key(bootKey) ||
		b.key == relay.Key(b.project) || b.key == relay.Key(b.control) {
		return counterBoot{}, recovery.ErrInvalid
	}
	return b, nil
}

func (b *counterBoot) serve(ctx context.Context, wire relay.Wire, jobs pgtrial.VisitJobs) error {
	route := relay.Route{Project: b.project, Generation: b.generation, Service: 1}
	link, err := relay.OpenSeries(wire, relay.Guest, route, b.key)
	clear(b.key[:])
	if err != nil {
		return errors.Join(err, wire.Close())
	}
	return pgtrial.ServeVisitGuest(ctx, link, route, b.control, jobs)
}

// Only a previously initialized cluster can enter this phase. Creating
// the visits table on the first reservation never provisions a disk.
func exerciseCounter(key control.Key) {
	root, err := os.OpenRoot("/")
	check(err)
	boot, err := readCounterBoot(root, key)
	check(err)
	info, err := root.Lstat("visitapp")
	check(err)
	if !info.Mode().IsRegular() || info.Size() > 4<<20 {
		panic("invalid counter program")
	}
	program, err := root.ReadFile("visitapp")
	check(err)
	image, err := guest.LoadCounterImage(program)
	check(err)
	check(root.Remove("visitapp"))
	check(root.Close())

	mountTestDisk("sf-pg17-volume", "1048576")
	runCounterBoot(&boot, image)
	fmt.Println("GUEST_VOLUME_postgres-counter")
}

func runCounterBoot(boot *counterBoot, image guest.CounterImage) {
	defer func() { check(syscall.Unmount("/volumes", 0)) }()
	store, err := postgresDisk(false, boot.project)
	defer func() { check(store.Close()) }()
	check(err)
	check(counterSpare("/volumes/b"))
	jobs := &counterJobs{
		blobs: os.DirFS("/source"), image: image,
		handoff: guest.PostgresHandoff{
			Store: store, Control: boot.control,
			A: postgresKey(boot.project, guest.VolumeA),
			B: postgresKey(boot.project, guest.VolumeB),
		},
	}
	wire := acceptHost()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	if err := boot.serve(ctx, wire, jobs); err != nil {
		// Never send job diagnostics or session contents to the console.
		panic("counter session failed")
	}
	assertEmpty()
	check(counterSpare("/volumes/b"))
}

func counterSpare(path string) (err error) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	lease, err := lockPostgresVolume(root)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, lease.Close()) }()
	if _, err := lease.Readdirnames(1); err != io.EOF {
		return errors.Join(recovery.ErrInvalid, err)
	}
	return nil
}
