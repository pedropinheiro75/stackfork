//go:build linux || darwin

package pgtrial

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// VisitJobs belongs to one guest supervisor. All calls are serial.
// Start checks the volume under lease and starts the database and app.
// It transfers the supervisor's application pipes, even on partial failure.
// Finish waits for both jobs, completes cleanup and checks the stopped
// control file under lease. On error Abort must retire any remaining work.
// All methods must honor their context, including during startup.
type VisitJobs interface {
	Start(context.Context, VisitBoot) (requests, replies *os.File, err error)
	Finish(context.Context) (control [32]byte, database, application JobExit, err error)
	Abort(context.Context) error
}

// ServeVisitGuest owns a fresh guest link through the final acknowledgement.
// Supply the route and stopped control digest from the trusted launcher.
func ServeVisitGuest(ctx context.Context, link *relay.Link, route relay.Route, control [32]byte, jobs VisitJobs) (err error) {
	if link == nil {
		return relay.ErrProtocol
	}
	defer link.Close()
	if jobs == nil {
		return relay.ErrProtocol
	}
	boot, err := ReceiveVisitBoot(ctx, link, route, control)
	if err != nil {
		return err
	}
	select {
	case <-link.Done():
		return relay.ErrProtocol
	default:
	}
	if err := expired(ctx); err != nil {
		return err
	}

	// Until the application is ready there may be no relay I/O to
	// interrupt. Cancel the work, leaving all job operations on PID 1.
	run, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-link.Done():
			cancel()
		case <-run.Done():
		}
	}()
	retired := false
	defer func() {
		cancel()
		if !retired {
			link.Close()
			cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			err = errors.Join(err, jobs.Abort(cleanup), expired(cleanup))
		}
	}()

	requests, replies, err := jobs.Start(run, boot)
	if err != nil {
		if requests != nil {
			requests.Close()
		}
		if replies != nil {
			replies.Close()
		}
		return err
	}
	if err := ServeVisitAppSession(run, link, boot.Prior, requests, replies); err != nil {
		return err
	}
	stopped, db, app, err := jobs.Finish(run)
	if err != nil {
		return err
	}
	retired = true
	if err := expired(run); err != nil {
		return err
	}
	if stopped == boot.Control {
		return relay.ErrProtocol
	}
	// The peer may close as soon as it writes K. That closes link.Done
	// even on success, so use the original deadline for the exchange.
	cancel()
	return ReportVisitExit(ctx, link, stopped, db, app)
}
