package pgtrial

import (
	"context"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

type fixture struct {
	t      *testing.T
	calls  []string
	row    string
	fail   string
	cancel context.CancelFunc
}

func (f *fixture) Start(context.Context) error {
	f.calls = append(f.calls, "start")
	if f.fail == "start" {
		return errors.New("private diagnostic")
	}
	return nil
}

func (f *fixture) Stop(ctx context.Context) error {
	f.calls = append(f.calls, "stop")
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil {
		f.t.Fatal("missing cleanup budget")
	}
	if f.fail == "cancel stop" {
		f.cancel()
	}
	if f.fail == "stop" {
		return errors.New("private diagnostic")
	}
	if f.fail == "late stop" {
		<-ctx.Done()
	}
	return nil
}

func (f *fixture) PSQL(ctx context.Context, args []string, input string) (guest.JobResult, error) {
	f.t.Helper()
	if ctx.Err() != nil {
		f.t.Fatal("client after cancellation")
	}
	flags := []string{"-X", "-w", "-qAt", "-h", "/run/pgtrial", "-p", "5432", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-f", "-"}
	if len(args) < len(flags) || !slices.Equal(args[:len(flags)], flags) {
		f.t.Fatal("unexpected psql options")
	}
	extra := args[len(flags):]
	var result guest.JobResult
	switch input {
	case "SELECT current_setting('server_version_num'), current_database(), current_user, inet_client_addr() IS NULL;\n":
		if len(extra) != 0 {
			f.t.Fatal("extra readiness arguments")
		}
		f.calls = append(f.calls, "ready")
		switch f.fail {
		case "starting":
			return result, ErrStarting
		case "retry":
			if len(f.calls) == 2 {
				return result, ErrStarting
			}
		case "partial":
			return guest.JobResult{Stdout: []byte("partial")}, ErrStarting
		case "starting exit":
			return guest.JobResult{ExitCode: 2}, ErrStarting
		case "starting diagnostic":
			return guest.JobResult{Stderr: []byte("private diagnostic")}, ErrStarting
		case "cancel ready":
			f.cancel()
			return result, ErrStarting
		case "identity":
			return guest.JobResult{Stdout: []byte("170012|other|postgres|t\n")}, nil
		}
		result.Stdout = []byte("170012|postgres|postgres|t\n")
	case "BEGIN;\nCREATE TABLE public.stackfork_probe (value text NOT NULL);\nINSERT INTO public.stackfork_probe VALUES (:'probe');\nCOMMIT;\nSELECT 'committed';\n":
		f.calls = append(f.calls, "write")
		if len(extra) != 2 || extra[0] != "-v" || !strings.HasPrefix(extra[1], "probe=") || f.row != "" {
			f.t.Fatal("bad or repeated write")
		}
		f.row = strings.TrimPrefix(extra[1], "probe=")
		if f.fail == "lost commit" {
			return result, ErrStarting
		}
		if f.fail == "cancel write" {
			f.cancel()
		}
		if f.fail != "missing commit" {
			result.Stdout = []byte("committed\n")
		}
	case "SELECT value FROM public.stackfork_probe;\n":
		f.calls = append(f.calls, "read")
		if len(extra) != 0 {
			f.t.Fatal("read received the expected value")
		}
		result.Stdout = []byte(f.row + "\n")
		switch f.fail {
		case "missing":
			result.Stdout = nil
		case "duplicate":
			result.Stdout = append(result.Stdout, result.Stdout...)
		case "changed":
			if result.Stdout[0] == 'a' {
				result.Stdout[0] = 'b'
			} else {
				result.Stdout[0] = 'a'
			}
		case "diagnostic":
			result.Stderr = []byte("private diagnostic")
		case "exit":
			result.ExitCode = 1
		case "lost read":
			return result, ErrStarting
		case "cancel read":
			f.cancel()
		}
	default:
		f.t.Fatal("unexpected SQL")
	}
	return result, nil
}

func TestCreateAndReopen(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	first := &fixture{t: t, fail: "retry"}
	value, err := Create(ctx, first)
	if err != nil || value == [32]byte{} || first.row != hex.EncodeToString(value[:]) || strings.Join(first.calls, " ") != "start ready ready write read stop" {
		t.Fatal(first.calls, err)
	}
	second := &fixture{t: t, row: first.row}
	if err := Reopen(ctx, second, value); err != nil || strings.Join(second.calls, " ") != "start ready read stop" {
		t.Fatal(second.calls, err)
	}
	value[0] ^= 1
	stale := &fixture{t: t, row: first.row}
	if err := Reopen(ctx, stale, value); err == nil || strings.Join(stale.calls, " ") != "start ready read stop" {
		t.Fatal(stale.calls, err)
	}
}

func TestReadAfterBoot(t *testing.T) {
	for _, want := range [][32]byte{{1}, {31: 255}} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		f := &fixture{t: t, row: hex.EncodeToString(want[:])}
		got, err := Read(ctx, f)
		cancel()
		if err != nil || got != want || strings.Join(f.calls, " ") != "start ready read stop" {
			t.Fatal(f.calls, err)
		}
	}
}

func TestReadRefusesInvalidRow(t *testing.T) {
	row := strings.Repeat("ab", 32)
	for _, bad := range []string{"", row[:63], row + "0", strings.ToUpper(row), row[:62] + "xy",
		strings.Repeat("0", 64), row + "\r", row + "\n" + row} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		f := &fixture{t: t, row: bad}
		got, err := Read(ctx, f)
		cancel()
		if err == nil || got != [32]byte{} || strings.Join(f.calls, " ") != "start ready read stop" {
			t.Errorf("accepted %q or skipped cleanup: %v, %v", bad, f.calls, err)
		}
	}
}

func TestReadDiscardsIncompleteResult(t *testing.T) {
	for _, failure := range []string{"identity", "missing", "duplicate", "diagnostic", "exit",
		"lost read", "cancel read", "cancel stop", "stop"} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			f := &fixture{t: t, row: strings.Repeat("ab", 32), fail: failure, cancel: cancel}
			got, err := Read(ctx, f)
			want := "start ready read stop"
			if failure == "identity" {
				want = "start ready stop"
			}
			if err == nil || got != [32]byte{} || strings.Join(f.calls, " ") != want {
				t.Fatal(f.calls, err)
			}
		})
	}
}

func TestNoValueOnFailure(t *testing.T) {
	const read = "start ready write read stop"
	for failure, want := range map[string]string{
		"start": "start stop", "partial": "start ready stop", "identity": "start ready stop", "cancel ready": "start ready stop",
		"starting exit": "start ready stop", "starting diagnostic": "start ready stop",
		"lost commit": "start ready write stop", "missing commit": "start ready write stop", "cancel write": "start ready write stop",
		"missing": read, "duplicate": read, "changed": read, "diagnostic": read, "exit": read, "lost read": read, "cancel read": read, "cancel stop": read, "stop": read,
	} {
		t.Run(failure, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			f := &fixture{t: t, fail: failure, cancel: cancel}
			value, err := Create(ctx, f)
			if err == nil || value != [32]byte{} || strings.Contains(err.Error(), "private") || strings.Join(f.calls, " ") != want {
				t.Fatal(f.calls, err)
			}
		})
	}
}

func TestSessionDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 125*time.Millisecond)
		defer cancel()
		f := &fixture{t: t, fail: "starting"}
		value, err := Create(ctx, f)
		if !errors.Is(err, context.DeadlineExceeded) || value != [32]byte{} || strings.Join(f.calls, " ") != "start ready ready ready stop" {
			t.Fatal(f.calls, err)
		}

		live, stop := context.WithTimeout(t.Context(), 10*time.Second)
		defer stop()
		f = &fixture{t: t, fail: "late stop"}
		if value, err := Create(live, f); err == nil || value != [32]byte{} || live.Err() != nil {
			t.Fatal("accepted cleanup after its own deadline", err)
		}
	})
}

func TestRefuseBeforeStart(t *testing.T) {
	f := &fixture{t: t}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	if Reopen(ctx, f, [32]byte{}) == nil {
		t.Fatal("accepted missing value")
	}
	cancel()
	for _, bad := range []context.Context{ctx, context.Background()} {
		if _, err := Create(bad, f); err == nil {
			t.Fatal("accepted invalid context")
		}
	}
	if len(f.calls) != 0 {
		t.Fatal(f.calls)
	}
}

type cancelledRuntime struct {
	*fixture
	atStart bool
}

func (r cancelledRuntime) Start(ctx context.Context) error {
	if r.atStart {
		r.cancel()
	}
	return ctx.Err()
}

func (r cancelledRuntime) PSQL(ctx context.Context, _ []string, _ string) (guest.JobResult, error) {
	r.cancel()
	return guest.JobResult{}, ctx.Err()
}

func TestAdapterCancellation(t *testing.T) {
	for _, atStart := range []bool{true, false} {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		f := &fixture{t: t, cancel: cancel}
		value, err := Create(ctx, cancelledRuntime{f, atStart})
		cancel()
		if !errors.Is(err, context.Canceled) || value != [32]byte{} || !slices.Equal(f.calls, []string{"stop"}) {
			t.Errorf("atStart=%t calls=%v error=%v", atStart, f.calls, err)
		}
	}
}
