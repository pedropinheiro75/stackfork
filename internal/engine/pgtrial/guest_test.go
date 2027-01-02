//go:build linux || darwin

package pgtrial

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

type visitJobs struct {
	database    func(context.Context, VisitBoot, [2]*os.File) error
	application func(context.Context, int64, [4]*os.File) error
	finish      func(context.Context) ([32]byte, JobExit, JobExit, error)
	abort       func(context.Context) error
}

func (j visitJobs) StartDatabase(ctx context.Context, boot VisitBoot, files [2]*os.File) error {
	return j.database(ctx, boot, files)
}

func (j visitJobs) StartApplication(ctx context.Context, prior int64, files [4]*os.File) error {
	return j.application(ctx, prior, files)
}

// Model the child's independent copies. As in visitapp, enable deadlines
// on the inherited descriptors before wrapping them with os.NewFile.
func inheritVisitFiles(t *testing.T, files ...*os.File) ([]*os.File, error) {
	t.Helper()
	var copies []*os.File
	for _, f := range files {
		fd, err := syscall.Dup(int(f.Fd()))
		if err != nil {
			return nil, err
		}
		syscall.CloseOnExec(fd)
		if err := syscall.SetNonblock(fd, true); err != nil {
			syscall.Close(fd)
			return nil, err
		}
		child := os.NewFile(uintptr(fd), "visit")
		t.Cleanup(func() { child.Close() })
		copies = append(copies, child)
	}
	return copies, nil
}

func requireReturnedFiles(t *testing.T, files []*os.File) {
	t.Helper()
	for _, f := range files {
		if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Error("parent retained job pipe", err)
		}
	}
}

func (j visitJobs) Finish(ctx context.Context) ([32]byte, JobExit, JobExit, error) {
	return j.finish(ctx)
}

func (j visitJobs) Abort(ctx context.Context) error {
	return j.abort(ctx)
}

func TestVisitGuestStartup(t *testing.T) {
	for _, name := range []string{"wrong project", "partial", "app failure", "between jobs", "disconnect", "cancel", "waiting for ready"} {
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
			var borrowed []*os.File
			var appStarted bool
			started := make(chan struct{})
			var aborted int
			partial, cleanup := errors.New("partial launch"), errors.New("cleanup failed")
			jobs := visitJobs{
				database: func(run context.Context, got VisitBoot, files [2]*os.File) error {
					borrowed = append(borrowed, files[:]...)
					if got != boot {
						t.Error("unexpected boot", got)
					}
					switch name {
					case "waiting for ready", "app failure":
						return nil
					}
					close(started)
					switch name {
					case "partial":
						return partial
					case "between jobs":
						<-run.Done()
						return nil
					}
					<-run.Done()
					return run.Err()
				},
				application: func(_ context.Context, prior int64, files [4]*os.File) error {
					appStarted = true
					requireReturnedFiles(t, borrowed)
					borrowed = append(borrowed, files[:]...)
					if name != "app failure" && name != "waiting for ready" {
						return partial
					}
					close(started)
					if name == "app failure" {
						return partial
					}
					// Keep the child reply writer open without announcing readiness.
					_, err := inheritVisitFiles(t, files[1])
					return err
				},
				abort: func(stop context.Context) error {
					aborted++
					if _, ok := stop.Deadline(); !ok || stop.Err() != nil {
						t.Error("missing cleanup budget")
					}
					requireReturnedFiles(t, borrowed)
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
			case "cancel", "between jobs":
				cancel()
			case "disconnect", "waiting for ready":
				host.Close()
			}
			err = <-done
			if aborted != 1 || !errors.Is(err, cleanup) || ctx.Err() == context.DeadlineExceeded {
				t.Fatal(err, aborted)
			}
			if appStarted != (name == "app failure" || name == "waiting for ready") {
				t.Fatal("unexpected application launch", appStarted)
			}
			if (name == "partial" || name == "app failure") && !errors.Is(err, partial) {
				t.Fatal(err)
			}
			if name == "disconnect" || name == "cancel" || name == "between jobs" {
				if !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			}
			requireVisitClosure(t, host)
		})
	}
}
