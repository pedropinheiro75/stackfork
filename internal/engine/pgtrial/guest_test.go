//go:build linux || darwin

package pgtrial

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

type visitJobs struct {
	start  func(context.Context, VisitBoot) (*os.File, *os.File, error)
	finish func(context.Context) ([32]byte, JobExit, JobExit, error)
	abort  func(context.Context) error
}

func (j visitJobs) Start(ctx context.Context, boot VisitBoot) (*os.File, *os.File, error) {
	return j.start(ctx, boot)
}

func (j visitJobs) Finish(ctx context.Context) ([32]byte, JobExit, JobExit, error) {
	return j.finish(ctx)
}

func (j visitJobs) Abort(ctx context.Context) error {
	return j.abort(ctx)
}

func TestVisitGuestStartup(t *testing.T) {
	for _, name := range []string{"wrong project", "partial", "disconnect", "cancel", "waiting for ready"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			store, start := visitStart(t)
			route := relay.Route{Project: start.Project, Generation: start.Generation, Service: 1}
			host, guest := visitRouteLinks(t, route)
			boot := VisitBoot{Fresh: true, Control: [32]byte{1}}
			record, err := boot.Encode(store, start)
			if err != nil {
				t.Fatal(err)
			}
			if name == "wrong project" {
				route.Project[0]++
			}
			_, send := visitPipe(t)
			read, _ := visitPipe(t)
			started := make(chan struct{})
			var aborted int
			partial, cleanup := errors.New("partial launch"), errors.New("cleanup failed")
			jobs := visitJobs{
				start: func(run context.Context, got VisitBoot) (*os.File, *os.File, error) {
					close(started)
					if got != boot {
						t.Error("unexpected boot", got)
					}
					switch name {
					case "partial":
						return send, nil, partial
					case "waiting for ready":
						return send, read, nil
					}
					<-run.Done()
					return nil, nil, run.Err()
				},
				abort: func(stop context.Context) error {
					aborted++
					if _, ok := stop.Deadline(); !ok || stop.Err() != nil {
						t.Error("missing cleanup budget")
					}
					if name == "partial" || name == "waiting for ready" {
						if _, err := send.Stat(); !errors.Is(err, os.ErrClosed) {
							t.Error("open request pipe", err)
						}
					}
					return cleanup
				},
			}
			done := make(chan error, 1)
			go func() { done <- ServeVisitGuest(ctx, guest, route, boot.Control, jobs) }()
			if _, err := host.Write(record); err != nil {
				t.Fatal(err)
			}
			if name == "wrong project" {
				if err := <-done; !errors.Is(err, errVisitBoot) || aborted != 0 {
					t.Fatal(err, aborted)
				}
				requireVisitClosure(t, host)
				return
			}
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			switch name {
			case "cancel":
				cancel()
			case "disconnect", "waiting for ready":
				host.Close()
			}
			err = <-done
			if aborted != 1 || !errors.Is(err, cleanup) || ctx.Err() == context.DeadlineExceeded {
				t.Fatal(err, aborted)
			}
			if name == "partial" && !errors.Is(err, partial) {
				t.Fatal(err)
			}
			if name == "disconnect" || name == "cancel" {
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			}
			requireVisitClosure(t, host)
		})
	}
}
