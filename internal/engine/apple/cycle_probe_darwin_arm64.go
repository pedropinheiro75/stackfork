//go:build enginevm

package apple

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

// Set only by a local trial build that formatted a new blank image.
var blankPin string

// CyclePrepared provisions a new trial once. A missing record in an
// existing directory never grants permission to create another volume.
func CyclePrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer) error {
	return runPrepared(ctx, root, base, bundle, kernel, out, &cycleRequest{})
}

// RepeatPrepared adds a warm read and a second idle shutdown to a fresh trial.
func RepeatPrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer) error {
	return runPrepared(ctx, root, base, bundle, kernel, out, &cycleRequest{repeat: true})
}

// RepeatIdlePrepared lets an unused warm URL expire instead of requiring
// a second read before the next idle shutdown.
func RepeatIdlePrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer) error {
	return runPrepared(ctx, root, base, bundle, kernel, out, &cycleRequest{repeat: true, autoIdle: true})
}

// RepeatReadURLPrepared is RepeatIdlePrepared with one private URL for every
// read after the first shutdown. The initial PUT and GET keep their own URLs.
func RepeatReadURLPrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer) error {
	return runPrepared(ctx, root, base, bundle, kernel, out, &cycleRequest{repeat: true, autoIdle: true, readURL: true})
}

type cycleDisk struct {
	next     uint64 // expected generation only after an explicit renewal
	repeat   bool
	phase    string
	owner    [32]byte
	path     string
	file     os.FileInfo
	expected recovery.Disk
}

func blankTemplate(bundle string) (recovery.Disk, error) {
	pin, err := hex.DecodeString(blankPin)
	if err != nil || len(pin) != 32 {
		return recovery.Disk{}, errBootFile
	}
	size, err := streamPinned(bundle, "blank.img", blankPin, io.Discard)
	if err != nil || size != 32<<20 {
		return recovery.Disk{}, errBootFile
	}
	return recovery.Disk{Size: size, SHA256: [32]byte(pin)}, nil
}

func blankDisk(bundle, project string) (*cycleDisk, error) {
	expected, err := blankTemplate(bundle)
	if err != nil {
		return nil, err
	}
	return &cycleDisk{
		phase: probe.CycleCreate, owner: sha256.Sum256([]byte(project)),
		expected: expected,
	}, nil
}

func (d *cycleDisk) create(ctx context.Context, bundle, journal string) error {
	d.path = filepath.Join(journal, "volume.img")
	if err := recovery.CopyDisk(ctx, filepath.Join(bundle, "blank.img"), d.path, d.expected); err != nil {
		return err
	}
	var err error
	d.file, err = os.Lstat(d.path)
	return err
}

// Only link the original private inode into this boot. Check the bytes
// at the name the launcher uses while the image is still detached.
func (d *cycleDisk) attach(ctx context.Context, dir string, start recovery.Record) error {
	if start.Phase != recovery.Starting || start.Project != ([32]byte{1}) || start.Volume != 1 {
		return recovery.ErrInvalid
	}
	valid := d.phase == probe.CycleCreate && start.Generation == 2 ||
		!d.repeat && d.phase == probe.CycleRead && start.Generation == 3 ||
		d.repeat && d.phase == probe.CycleWarm && start.Generation == 3 ||
		d.repeat && d.phase == probe.CycleAgain && start.Generation == 4 ||
		d.repeat && d.phase == probe.CycleContinue && d.next >= 4 && start.Generation == d.next
	if !valid {
		return recovery.ErrInvalid
	}
	path := filepath.Join(dir, "volume.img")
	if err := os.Link(d.path, path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil || !os.SameFile(d.file, info) || info.Sys().(*syscall.Stat_t).Nlink != 2 {
		return recovery.ErrInvalid
	}
	disk, err := recovery.InspectDisk(ctx, path)
	if err != nil || disk != d.expected {
		return recovery.ErrInvalid
	}
	return nil
}

func (o *probeOwner) resume(ctx context.Context, first recovery.Record, previous string) error {
	// Until Arm succeeds no gate owns the sleeping record. A failed
	// inspection or cancellation must not leave an offer without a listener.
	sleeping := first
	sleeping.Phase = recovery.Sleeping
	if err := o.prepareRead(ctx); err != nil {
		_, stop := o.store.Update(sleeping, recovery.Stopped)
		return errors.Join(err, stop)
	}
	return o.armRead(ctx, sleeping, previous, "")
}

func (o *probeOwner) armRead(ctx context.Context, sleeping recovery.Record, previous, previousHash string) error {
	for {
		next, err := o.readBoot(ctx, sleeping, previous, previousHash)
		if err != nil || next.Generation == 0 {
			return err
		}
		sleeping = next
		if err := o.prepareRead(ctx); err != nil {
			_, stop := o.store.Update(sleeping, recovery.Stopped)
			return errors.Join(err, stop)
		}
		if o.checkpoint != nil && o.disk.phase == probe.CycleContinue && sleeping.Generation == o.checkpoint.generation {
			if err := o.saveCheckpoint(ctx, sleeping, previous); err != nil {
				_, stop := o.store.Update(sleeping, recovery.Stopped)
				return errors.Join(err, stop)
			}
			return nil
		}
		// Do not advertise a renewal if the owner cannot allow the
		// full demand window and another bounded launch.
		if o.disk.phase == probe.CycleContinue && !canRenew(ctx) {
			_, err := o.store.Update(sleeping, recovery.Stopped)
			return errors.Join(ctx.Err(), err)
		}
	}
}

func canRenew(ctx context.Context) bool {
	end, ok := ctx.Deadline()
	return ok && ctx.Err() == nil && time.Until(end) >= probeLifetime
}

// Return the exact sleeping record only after the process has exited
// and the route and disk are detached. A zero record ends the trial.
func (o *probeOwner) readBoot(ctx context.Context, sleeping recovery.Record, previous, previousHash string) (next recovery.Record, result error) {
	armed := false
	defer func() {
		if !armed {
			_, err := o.store.Update(sleeping, recovery.Stopped)
			result = errors.Join(result, err)
		}
	}()
	if o.receiptManifest != "" && o.disk.phase == probe.CycleAgain {
		revoke, err := o.issueReceipt(filepath.Dir(o.disk.path), o.receiptManifest, sleeping, previous)
		if err != nil {
			return next, err
		}
		defer func() { result = errors.Join(result, revoke()) }()
	}
	g, err := wake.Open(o.store, sleeping.Key, 12*time.Second)
	if err != nil {
		return next, err
	}
	start := sleeping
	start.Phase = recovery.Starting
	start.Generation++
	reads := o.requests()
	if reads.warm && o.readPath != "" && o.receiptManifest == "" {
		reads.generation = start.Generation
	}
	reads.demand = make(chan recovery.Record, 1)
	reads.previous = previous
	reads.previousHash = previousHash
	route := forward.Route{Service: o.port.Service(), Generation: start.Generation}
	if err := g.Arm(sleeping, o.port, route, func(ctx context.Context, r forward.Route, c net.Conn) { reads.serve(ctx, g, r, c) }); err != nil {
		return next, err
	}
	armed = true
	if err := o.run(ctx, g, start, reads); err != nil {
		// Teardown can fail after the idle decision was saved.
		return next, errors.Join(err, g.Stop())
	}
	if reads.warm && !reads.terminal() {
		if reads.renew.Load() {
			o.disk.next = start.Generation + 1
		}
		start.Phase = recovery.Sleeping
		return start, nil
	}
	return next, nil
}

// Finish has reaped the previous launcher and removed its boot directory.
func (o *probeOwner) prepareRead(ctx context.Context) error {
	d := o.disk
	saved, err := recovery.InspectDisk(ctx, d.path)
	if err != nil || saved.Size != d.expected.Size || saved == d.expected {
		return recovery.ErrInvalid
	}
	switch {
	case d.phase == probe.CycleCreate && !d.repeat:
		d.phase = probe.CycleRead
	case d.phase == probe.CycleCreate && d.repeat:
		d.phase = probe.CycleWarm
	case d.repeat && d.next >= 4 && (d.phase == probe.CycleWarm || d.phase == probe.CycleContinue):
		d.phase = probe.CycleContinue
	case d.phase == probe.CycleWarm && d.repeat:
		d.phase = probe.CycleAgain
	default:
		return recovery.ErrInvalid
	}
	d.expected = saved
	return o.current()
}
