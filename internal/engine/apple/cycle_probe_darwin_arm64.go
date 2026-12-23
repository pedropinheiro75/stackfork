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

type cycleDisk struct {
	phase    string
	owner    [32]byte
	path     string
	file     os.FileInfo
	expected recovery.Disk
}

func blankDisk(bundle, project string) (*cycleDisk, error) {
	pin, err := hex.DecodeString(blankPin)
	if err != nil || len(pin) != 32 {
		return nil, errBootFile
	}
	size, err := streamPinned(bundle, "blank.img", blankPin, io.Discard)
	if err != nil || size != 32<<20 {
		return nil, errBootFile
	}
	return &cycleDisk{
		phase: probe.CycleCreate, owner: sha256.Sum256([]byte(project)),
		expected: recovery.Disk{Size: 32 << 20, SHA256: [32]byte(pin)},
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
	if start.Phase != recovery.Starting || start.Project != ([32]byte{1}) || start.Volume != 1 ||
		!((d.phase == probe.CycleCreate && start.Generation == 2) || (d.phase == probe.CycleRead && start.Generation == 3)) {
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

func (o *probeOwner) resume(ctx context.Context, first recovery.Record, previous string) (result error) {
	// Until Arm succeeds no gate owns the sleeping record. A failed
	// inspection or cancellation must not leave an offer without a listener.
	sleeping := first
	sleeping.Phase = recovery.Sleeping
	armed := false
	defer func() {
		if !armed {
			_, err := o.store.Update(sleeping, recovery.Stopped)
			result = errors.Join(result, err)
		}
	}()
	if err := o.prepareRead(ctx); err != nil {
		return err
	}
	g, err := wake.Open(o.store, first.Key, 12*time.Second)
	if err != nil {
		return err
	}
	start := sleeping
	start.Phase = recovery.Starting
	start.Generation++
	reads := o.requests()
	reads.demand = make(chan recovery.Record, 1)
	reads.previous = previous
	route := forward.Route{Service: o.port.Service(), Generation: start.Generation}
	if err := g.Arm(sleeping, o.port, route, func(ctx context.Context, r forward.Route, c net.Conn) { reads.serve(ctx, g, r, c) }); err != nil {
		return err
	}
	armed = true
	return o.run(ctx, g, start, reads)
}

// Finish has reaped the first launcher and removed its boot directory.
func (o *probeOwner) prepareRead(ctx context.Context) error {
	d := o.disk
	saved, err := recovery.InspectDisk(ctx, d.path)
	if err != nil || saved.Size != d.expected.Size || saved == d.expected {
		return recovery.ErrInvalid
	}
	d.phase, d.expected = probe.CycleRead, saved
	return o.current()
}
