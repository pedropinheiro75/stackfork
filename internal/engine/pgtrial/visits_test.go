package pgtrial

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

type visitFixture struct {
	fixture
	initial    string
	receipts   []string
	afterFirst func()
}

func (f *visitFixture) PSQL(ctx context.Context, args []string, input string) (guest.JobResult, error) {
	if input == identity {
		return f.fixture.PSQL(ctx, args, input)
	}
	flags := []string{"-X", "-w", "-qAt", "-h", "/run/pgtrial", "-p", "5432", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-f", "-"}
	if ctx.Err() != nil || !slices.Equal(args, flags) {
		f.t.Fatal("late or unexpected client")
	}
	result := guest.JobResult{Stdout: []byte(f.initial)}
	switch input {
	case "CREATE TABLE public.visits (visited_at timestamptz NOT NULL DEFAULT now());\nSELECT count(*) FROM public.visits;\n":
		f.calls = append(f.calls, "create")
	case "SELECT count(*) FROM public.visits;\n":
		f.calls = append(f.calls, "count")
		if f.fail == "missing" {
			return guest.JobResult{ExitCode: 3, Stderr: []byte("private")}, nil
		}
	case "BEGIN;\nINSERT INTO public.visits DEFAULT VALUES;\nCOMMIT;\nSELECT 'committed', count(*) FROM public.visits;\n":
		f.calls = append(f.calls, "insert")
		if len(f.receipts) == 0 {
			f.t.Fatal("unrequested insert")
		}
		result.Stdout = []byte(f.receipts[0])
		f.receipts = f.receipts[1:]
		switch f.fail {
		case "lost commit":
			return guest.JobResult{}, ErrStarting
		case "diagnostic":
			result.Stderr = []byte("private")
		case "exit":
			result.ExitCode = 3
		case "cancel write":
			f.cancel()
		}
	default:
		f.t.Fatal("unexpected SQL")
	}
	return result, nil
}

func (f *visitFixture) event(ctx context.Context, name string) error {
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
		f.t.Fatal("application called outside budget")
	}
	f.calls = append(f.calls, name)
	if f.fail == name {
		return errors.New("private")
	}
	return nil
}

func (f *visitFixture) Ready(ctx context.Context, n int64) error {
	return f.event(ctx, fmt.Sprintf("open%d", n))
}

func (f *visitFixture) Next(ctx context.Context) (bool, error) {
	err := f.event(ctx, "next")
	if f.fail == "cancel next" {
		f.cancel()
	}
	return len(f.receipts) > 0, err
}

func (f *visitFixture) Reply(ctx context.Context, n int64) error {
	err := f.event(ctx, fmt.Sprintf("reply%d", n))
	if err == nil && n == 1 && f.afterFirst != nil {
		f.afterFirst()
	}
	return err
}

func (f *visitFixture) check(fresh, wantError bool, want string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	f.cancel = cancel
	err := ServeVisits(ctx, f, fresh, f)
	if (err != nil) != wantError || err != nil && strings.Contains(err.Error(), "private") {
		f.t.Fatalf("unexpected session result %v", err)
	}
	if got := strings.Join(f.calls, " "); got != "start ready "+want+"stop" {
		f.t.Fatalf("calls %s", got)
	}
}

func TestVisits(t *testing.T) {
	f := fixture{t: t}
	fresh := visitFixture{fixture: f, initial: "0\n", receipts: []string{"committed|1\n", "committed|2\n"}}
	fresh.afterFirst = func() {
		other := visitFixture{fixture: f, initial: "0\n", receipts: []string{"committed|1\n"}}
		other.check(true, false, "create open0 next insert reply1 next ")
	}
	fresh.check(true, false, "create open0 next insert reply1 next insert reply2 next ")
	quiet := visitFixture{fixture: f, initial: "2\n"}
	quiet.check(false, false, "count open2 next ")
	reopen := visitFixture{fixture: f, initial: "2\n", receipts: []string{"committed|3\n"}}
	reopen.check(false, false, "count open2 next insert reply3 next ")
}

func TestVisitsRequireInitialCount(t *testing.T) {
	for _, initial := range []string{"", "0", "-1\n", "00\n", "+1\n", "9223372036854775808\n", "0\n0\n", "private\n"} {
		f := visitFixture{fixture: fixture{t: t}, initial: initial}
		f.check(false, true, "count ")
	}
	fresh := visitFixture{fixture: fixture{t: t}, initial: "1\n"}
	fresh.check(true, true, "create ")
	full := visitFixture{fixture: fixture{t: t}, initial: "9223372036854775807\n", receipts: []string{""}}
	full.check(false, true, "count open9223372036854775807 next ")
}

func TestVisitsNeverReplay(t *testing.T) {
	const insert = "count open0 next insert "
	for _, tc := range []struct{ fail, want string }{
		{"identity", ""},
		{"missing", "count "},
		{"open0", "count open0 "},
		{"next", "count open0 next "},
		{"cancel next", "count open0 next "},
		{"cancel write", insert},
		{"lost commit", insert},
		{"diagnostic", insert},
		{"exit", insert},
		{"reply1", insert + "reply1 "},
		{"stop", insert + "reply1 next "},
	} {
		t.Run(tc.fail, func(t *testing.T) {
			f := visitFixture{fixture: fixture{t: t, fail: tc.fail}, initial: "0\n", receipts: []string{"committed|1\n"}}
			f.check(false, true, tc.want)
		})
	}
	for _, reply := range []string{"", "private", "1\n", "committed|0\n", "committed|2\n", "committed|1", "committed|1\ncommitted|1\n"} {
		f := visitFixture{fixture: fixture{t: t}, initial: "0\n", receipts: []string{reply}}
		f.check(false, true, insert)
	}
}
