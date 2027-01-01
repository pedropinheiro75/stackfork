//go:build linux || darwin

package pgtrial

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func visitPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return r, w
}

type pipeApp struct {
	left  int
	trace []int64
	lose  bool
}

func (a *pipeApp) Ready(_ context.Context, n int64) error {
	a.trace = append(a.trace, n)
	return nil
}
func (a *pipeApp) Next(context.Context) (bool, error) { return a.left > 0, nil }
func (a *pipeApp) Reply(_ context.Context, n int64) error {
	a.trace = append(a.trace, n)
	a.left--
	if a.lose {
		return errors.New("private")
	}
	return nil
}

func TestVisitPipes(t *testing.T) {
	for _, tc := range []struct {
		name           string
		prior, initial int64
		visits         int
		fail           string
		want           []int64
		inserts        int
	}{
		{"fresh", 0, 0, 2, "", []int64{0, 1, 2}, 2},
		{"restart", 2, 2, 1, "", []int64{2, 3}, 1},
		{"quiet", 2, 2, 0, "", []int64{2}, 0},
		{"wrong prior", 1, 2, 1, "prior", nil, 0},
		{"lost commit", 0, 0, 2, "lost commit", []int64{0}, 1},
		{"lost reply", 0, 0, 2, "reply", []int64{0, 1}, 1},
		{"stop failed", 2, 2, 1, "stop", []int64{2, 3}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			req, send := visitPipe(t)
			read, res := visitPipe(t)
			app := &pipeApp{left: tc.visits, lose: tc.fail == "reply"}
			done := make(chan error, 1)
			go func() { done <- DriveVisits(ctx, tc.prior, app, send, read) }()
			db := visitFixture{fixture: fixture{t: t, fail: tc.fail}, initial: fmt.Sprintln(tc.initial)}
			for i := range tc.visits {
				db.receipts = append(db.receipts, fmt.Sprintf("committed|%d\n", tc.initial+int64(i+1)))
			}
			serverErr := ServeVisitPipes(ctx, &db, tc.initial == 0, req, res)
			clientErr := <-done
			for _, err := range []error{serverErr, clientErr} {
				if (err != nil) != (tc.fail != "") || err != nil && strings.Contains(err.Error(), "private") {
					t.Fatalf("server %v, driver %v", serverErr, clientErr)
				}
			}
			if ctx.Err() != nil || !slices.Equal(app.trace, tc.want) || strings.Count(strings.Join(db.calls, " "), "insert") != tc.inserts || db.calls[len(db.calls)-1] != "stop" {
				t.Fatalf("context %v, trace %v, calls %v", ctx.Err(), app.trace, db.calls)
			}
		})
	}
}

func TestVisitPipeBadRequest(t *testing.T) {
	const two = "\x00\x00\x00\x00\x00\x00\x00\x02"
	for _, raw := range []string{"", "V", "V" + two[:7], "V" + two[:7] + "\x01", "R" + two, "S" + two + "V" + two} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		req, send := visitPipe(t)
		read, res := visitPipe(t)
		if _, err := send.WriteString(raw); err != nil {
			t.Fatal(err)
		}
		send.Close()
		db := visitFixture{fixture: fixture{t: t}, initial: "2\n"}
		err := ServeVisitPipes(ctx, &db, false, req, res)
		cancel()
		checkVisitClosed(t, req, res)
		peer := visitPipes{in: read, total: 2}
		if err == nil || strings.Join(db.calls, " ") != "start ready count stop" || !peer.expect('R') || !peer.end() {
			t.Fatalf("accepted %q", raw)
		}
	}
}

func TestVisitPipeBadReply(t *testing.T) {
	const zero = "\x00\x00\x00\x00\x00\x00\x00\x00"
	const one = "\x00\x00\x00\x00\x00\x00\x00\x01"
	for _, raw := range []string{"", "A", "A" + zero, "R" + one, "A" + one, "A" + one + "D" + zero, "A" + one + "D" + one + "!"} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		_, send := visitPipe(t)
		read, res := visitPipe(t)
		if _, err := res.WriteString("R" + zero + raw); err != nil {
			t.Fatal(err)
		}
		res.Close()
		app := &pipeApp{left: 1}
		err := DriveVisits(ctx, 0, app, send, read)
		cancel()
		if err == nil || (len(app.trace) == 2) != strings.HasPrefix(raw, "A"+one) {
			t.Fatalf("bad reply %q, trace %v", raw, app.trace)
		}
	}
}

func checkVisitClosed(t *testing.T, ends ...*os.File) {
	t.Helper()
	for _, f := range ends {
		if f != nil {
			if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("%s not closed: %v", f.Name(), err)
			}
		}
	}
}

func TestVisitPipeRefusal(t *testing.T) {
	for _, side := range []string{"server", "driver"} {
		cases := []string{"no deadline", "cancelled", "nil reader", "nil writer", "same end", "regular reader", "regular writer"}
		if side == "driver" {
			cases = append(cases, "negative prior", "nil app")
		}
		for _, reason := range cases {
			t.Run(side+"/"+reason, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				in, send := visitPipe(t)
				read, out := visitPipe(t)
				db := &visitFixture{fixture: fixture{t: t}, initial: "0\n"}
				var app Visits = db
				var prior int64
				switch reason {
				case "no deadline":
					ctx = context.Background()
				case "cancelled":
					cancel()
				case "nil reader":
					in = nil
				case "nil writer":
					out.Close()
					out = nil
				case "same end":
					in = out
				case "regular reader", "regular writer":
					file, err := os.CreateTemp(t.TempDir(), "regular")
					if err != nil {
						t.Fatal(err)
					}
					defer file.Close()
					if reason == "regular reader" {
						in = file
					} else {
						out.Close()
						out = file
					}
				case "negative prior":
					prior = -1
				case "nil app":
					app = nil
				}
				peer := visitPipes{in: read, out: send, total: prior}
				if side == "driver" && peer.send('R') != nil {
					t.Fatal("cannot seed readiness")
				}
				send.Close()
				var err error
				if side == "driver" {
					err = DriveVisits(ctx, prior, app, out, in)
				} else {
					err = ServeVisitPipes(ctx, db, false, in, out)
				}
				checkVisitClosed(t, in, out)
				if err == nil || len(db.calls) != 0 || !peer.end() {
					t.Fatalf("expected refusal without traffic, got %v, calls %v", err, db.calls)
				}
				switch reason {
				case "cancelled":
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("lost cancellation: %v", err)
					}
				case "negative prior", "nil app":
				default:
					if err.Error() != "invalid visit pipes" {
						t.Fatalf("expected rejection before I/O, got %v", err)
					}
				}
				if reason == "regular writer" {
					if info, err := os.Stat(out.Name()); err != nil || info.Size() != 0 {
						t.Fatalf("unexpected output: %v, %v", info, err)
					}
				}
			})
		}
	}
}

func TestVisitPipeInterrupt(t *testing.T) {
	for _, side := range []string{"server", "driver"} {
		for _, how := range []string{"cancel", "deadline"} {
			t.Run(side+"/"+how, func(t *testing.T) {
				in, send := visitPipe(t)
				read, out := visitPipe(t)
				peer := visitPipes{in: read, out: send}
				if err := read.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
					t.Fatal(err)
				}
				db := &visitFixture{fixture: fixture{t: t}, initial: "0\n"}
				app := &pipeApp{left: 2}
				timeout, cause := 5*time.Second, context.Canceled
				if how == "deadline" {
					timeout, cause = 500*time.Millisecond, context.DeadlineExceeded
				}
				ctx, cancel := context.WithTimeout(t.Context(), timeout)
				defer cancel()
				done := make(chan error, 1)
				if side == "server" {
					go func() { done <- ServeVisitPipes(ctx, db, false, in, out) }()
					if !peer.expect('R') {
						t.Fatal("no readiness")
					}
				} else {
					go func() { done <- DriveVisits(ctx, 0, app, out, in) }()
					if peer.send('R') != nil || !peer.expect('V') {
						t.Fatal("no visit")
					}
				}
				if how == "cancel" {
					cancel()
				}
				select {
				case err := <-done:
					checkVisitClosed(t, in, out)
					if err == nil || !peer.end() {
						t.Fatalf("expected abort without further frames, got %v", err)
					}
					if side == "server" {
						if !errors.Is(err, cause) || strings.Join(db.calls, " ") != "start ready count stop" {
							t.Fatalf("server: %v, calls %v", err, db.calls)
						}
					} else if !errors.Is(expired(ctx), cause) || !slices.Equal(app.trace, []int64{0}) {
						t.Fatalf("driver: %v, trace %v", err, app.trace)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("blocked after interruption")
				}
			})
		}
	}
}
