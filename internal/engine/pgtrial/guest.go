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
// Both starts borrow their pipe ends until they return. Pass them to the
// child in order, without reading readiness or retaining a parent copy.
// StartDatabase checks the volume under lease and lends the child only
// the create flag and its request reader and reply writer. StartApplication
// gives the diskless app the prior count, its request reader and reply
// writer, then the database request writer and reply reader.
//
// The session context lasts through Finish and is canceled before Abort.
// Honor cancellation without scheduling child signals or waits on another
// goroutine. Finish waits for both jobs, completes cleanup and checks the
// stopped control file under lease. Abort retires any remaining work.
type VisitJobs interface {
	StartDatabase(context.Context, VisitBoot, [2]*os.File) error
	StartApplication(context.Context, int64, [4]*os.File) error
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

	if err := serveVisitPair(run, link, boot, jobs); err != nil {
		return err
	}
	stopped, db, app, err := jobs.Finish(run)
	if err != nil {
		return err
	}
	retired = db.Reaped && app.Reaped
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

// visitEnds holds requests first and replies second, in child file order.
type visitEnds [2]*os.File

func (ends visitEnds) close() {
	ends[0].Close()
	ends[1].Close()
}

func visitChannel() (server, client visitEnds, err error) {
	requests, send, err := os.Pipe()
	if err != nil {
		return visitEnds{}, visitEnds{}, err
	}
	receive, replies, err := os.Pipe()
	if err != nil {
		requests.Close()
		send.Close()
		return visitEnds{}, visitEnds{}, err
	}
	return visitEnds{requests, replies}, visitEnds{send, receive}, nil
}

func serveVisitPair(ctx context.Context, link *relay.Link, boot VisitBoot, jobs VisitJobs) error {
	db, toDB, err := visitChannel()
	if err != nil {
		return err
	}
	app, toApp, err := visitChannel()
	if err != nil {
		db.close()
		toDB.close()
		return err
	}

	// Close each set as soon as the child has inherited it. Keeping
	// even one extra writer here can prevent a clean stop at EOF.
	if err = expired(ctx); err == nil {
		err = jobs.StartDatabase(ctx, boot, db)
	}
	db.close()
	if err == nil {
		err = expired(ctx)
	}
	if err == nil {
		err = jobs.StartApplication(ctx, boot.Prior, [4]*os.File{app[0], app[1], toDB[0], toDB[1]})
	}
	app.close()
	toDB.close()
	if err != nil {
		toApp.close()
		return err
	}
	return ServeVisitAppSession(ctx, link, boot.Prior, toApp[0], toApp[1])
}
