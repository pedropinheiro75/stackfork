//go:build linux || darwin

package pgtrial

import (
	"context"
	"encoding/binary"
	"io"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// JobUsage holds memory.peak and cpu.stat usage_usec for one guest cgroup.
type JobUsage struct {
	PeakBytes, CPUUsec uint64
}

// JobExit comes from the guest supervisor after it collects a child.
// A zero wait status alone cannot distinguish a running job from success.
type JobExit struct {
	Reaped   bool
	Status   syscall.WaitStatus
	OOMKills uint64
	Usage    JobUsage
}

func (j JobExit) clean() bool {
	return j.Reaped && j.Status.Exited() && j.Status.ExitStatus() == 0 && j.OOMKills == 0
}

// VisitExit is provisional until the launcher exits and the host verifies
// the detached disk. Control identifies the new stopped control file.
type VisitExit struct {
	Control               [32]byte
	Database, Application JobUsage
}

func (e VisitExit) valid() bool {
	return e.Control != [32]byte{} &&
		e.Database.PeakBytes > 0 && e.Database.PeakBytes <= 80<<20 &&
		e.Database.CPUUsec > 0 && e.Database.CPUUsec <= 25e6 &&
		e.Application.PeakBytes > 0 && e.Application.PeakBytes <= 24<<20 &&
		e.Application.CPUUsec > 0 && e.Application.CPUUsec <= 20e6
}

// ReportVisitExit takes the guest link after ServeVisitAppSession succeeds.
// Reap both jobs and read the stopped control file under lease first.
func ReportVisitExit(ctx context.Context, link *relay.Link, control [32]byte, db, app JobExit) error {
	return lifecycleExchange(ctx, link, true, func() error {
		exit := VisitExit{Control: control, Database: db.Usage, Application: app.Usage}
		if !db.clean() || !app.clean() || !exit.valid() {
			return relay.ErrProtocol
		}
		frame, err := binary.Append([]byte{'E'}, binary.BigEndian, exit)
		if err != nil {
			return err
		}
		if _, err := link.Write(frame); err != nil {
			return err
		}
		var ack [1]byte
		if _, err := io.ReadFull(link, ack[:]); err != nil {
			return err
		}
		if ack[0] != 'K' {
			return relay.ErrProtocol
		}
		return nil
	})
}

// StopWithReceipt replaces Stop for a client opened by VisitBoot.OpenClient.
// It consumes the client and link even if the final exchange fails.
func (c *VisitClient) StopWithReceipt(ctx context.Context) (VisitExit, error) {
	link := c.link
	var exit VisitExit
	err := lifecycleExchange(ctx, link, true, func() error {
		if c.control == [32]byte{} {
			return relay.ErrProtocol
		}
		if err := c.Stop(ctx); err != nil {
			return err
		}
		var tag [1]byte
		if _, err := io.ReadFull(link, tag[:]); err != nil {
			return err
		}
		if tag[0] != 'E' {
			return relay.ErrProtocol
		}
		if err := binary.Read(link, binary.BigEndian, &exit); err != nil {
			return err
		}
		if !exit.valid() || exit.Control == c.control {
			return relay.ErrProtocol
		}
		_, err := link.Write([]byte{'K'})
		return err
	})
	c.link = nil
	if err != nil {
		return VisitExit{}, err
	}
	return exit, nil
}
