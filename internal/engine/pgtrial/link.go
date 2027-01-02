//go:build linux || darwin

package pgtrial

import (
	"context"
	"encoding/binary"
	"io"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// ServeVisitAppSession sends VisitBootReady after both jobs report Prior.
const VisitBootReady byte = 'B'

// OpenClient sends the current reservation on a fresh series link. The
// caller keeps exclusive ownership of the journal through launch. Wait
// for the supervisor before using slot 2 to check the application's count.
func (b VisitBoot) OpenClient(ctx context.Context, link *relay.Link, store *recovery.Store, start recovery.Record) (*VisitClient, error) {
	var client *VisitClient
	err := bootExchange(ctx, link, func() error {
		record, err := b.Encode(store, start)
		if err != nil {
			return err
		}
		if err := expired(ctx); err != nil {
			return err
		}
		if _, err := link.Write(record); err != nil {
			return err
		}
		var ready [1]byte
		if _, err := io.ReadFull(link, ready[:]); err != nil {
			return err
		}
		if ready[0] != VisitBootReady {
			return relay.ErrProtocol
		}
		client, err = OpenVisitClient(ctx, link, b.Prior)
		return err
	})
	if err != nil {
		return nil, err
	}
	client.control = b.Control
	return client, nil
}

// ReceiveVisitBoot reads one record from the guest's fresh series link.
// Supply the expected route and stopped digest separately. Verify the disk
// under lease before starting either job, then use ServeVisitAppSession
// for readiness and visits. Close the link on any failure.
func ReceiveVisitBoot(ctx context.Context, link *relay.Link, route relay.Route, control [32]byte) (VisitBoot, error) {
	var boot VisitBoot
	err := bootExchange(ctx, link, func() error {
		data := make([]byte, binary.Size(visitRecord{}))
		if _, err := io.ReadFull(link, data); err != nil {
			return err
		}
		var err error
		boot, err = DecodeVisitBoot(data, route)
		if err != nil || boot.Control != control {
			return errVisitBoot
		}
		return nil
	})
	if err != nil {
		return VisitBoot{}, err
	}
	return boot, nil
}

func bootExchange(ctx context.Context, link *relay.Link, run func() error) error {
	return lifecycleExchange(ctx, link, false, run)
}

// Interrupt control I/O on cancellation. A final exchange owns the link
// through close. Its peer may already have closed after the last byte.
func lifecycleExchange(ctx context.Context, link *relay.Link, final bool, run func() error) (err error) {
	if link == nil {
		return errVisitBoot
	}
	defer func() {
		if final || err != nil {
			link.Close()
		}
	}()
	deadline, ok := ctx.Deadline()
	if !ok {
		return errVisitBoot
	}
	if err = expired(ctx); err != nil {
		return err
	}
	if err = link.SetDeadline(deadline); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { link.Close() })
	err = run()
	if !stop() {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	if !final {
		if err = link.SetDeadline(time.Time{}); err != nil {
			return err
		}
	}
	return expired(ctx)
}
