//go:build linux || darwin

package pgtrial

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

func inert(t *testing.T, dir, mode string) *processes {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return &processes{launch: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, exe, append([]string{"-test.run=^TestProcessHelper$", "--", mode, name}, args...)...)
		cmd.Dir = dir
		return cmd
	}}
}

// Every role runs this test binary in the trial's temporary directory.
func TestProcessHelper(t *testing.T) {
	if len(os.Args) < 5 || os.Args[2] != "--" {
		return
	}
	mode, name, args := os.Args[3], os.Args[4], os.Args[5:]
	if os.Getenv("LC_ALL") != "C" || os.Getenv("TZ") != "Etc/UTC" ||
		os.Getenv("PATH") != "/usr/lib/postgresql/17/bin:/bin" || os.Getenv("PGHOST") != "" {
		os.Exit(11)
	}
	if name == "/usr/lib/postgresql/17/bin/postgres" {
		if !slices.Equal(args, []string{"-D", "/data/cluster", "-c", "listen_addresses=", "-k", "/run/pgtrial", "-p", "5432"}) {
			os.Exit(12)
		}
		if mode == "early" {
			os.Exit(0)
		}
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, os.Interrupt)
		if os.WriteFile("ready", nil, 0600) != nil {
			os.Exit(13)
		}
		select {
		case <-stop:
			if mode == "hang" {
				time.Sleep(30 * time.Second)
				os.Exit(14)
			}
			if mode == "server overflow" {
				fmt.Fprint(os.Stderr, strings.Repeat("x", guest.OutputLimit+1))
			}
			if os.Remove("ready") != nil {
				os.Exit(15)
			}
			os.Exit(0)
		case <-time.After(30 * time.Second):
			os.Exit(16)
		}
	}
	if name != "/usr/lib/postgresql/17/bin/psql" || len(args) < 2 {
		os.Exit(17)
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(18)
	}
	if strings.HasPrefix(mode, "starting") {
		fmt.Fprint(os.Stderr, "psql: error: connection to server on socket \"/run/pgtrial/.s.PGSQL.5432\" failed: FATAL:  the database system is starting up\n")
		switch mode {
		case "starting-extra":
			fmt.Fprintln(os.Stderr, "another failure")
		case "starting-output":
			fmt.Println("partial")
		case "starting-code":
			os.Exit(1)
		}
		os.Exit(2)
	}
	switch string(input) {
	case identity:
		_, retry := os.Stat("probed")
		_, ready := os.Stat("ready")
		if retry != nil || ready != nil {
			if os.WriteFile("probed", nil, 0600) != nil {
				os.Exit(19)
			}
			fmt.Fprint(os.Stderr, "psql: error: connection to server on socket \"/run/pgtrial/.s.PGSQL.5432\" failed: No such file or directory\n"+
				"\tIs the server running locally and accepting connections on that socket?\n")
			if mode == "ambiguous" {
				fmt.Fprintln(os.Stderr, "another failure")
			}
			os.Exit(2)
		}
		fmt.Println("170012|postgres|postgres|t")
	case writeRow:
		if mode == "blocked" {
			if os.WriteFile("blocked", nil, 0600) != nil {
				os.Exit(23)
			}
			time.Sleep(30 * time.Second)
			os.Exit(24)
		}
		value, ok := strings.CutPrefix(args[len(args)-1], "probe=")
		if !ok || mode == "reopen" || os.WriteFile("row", []byte(value), 0600) != nil {
			os.Exit(20)
		}
		fmt.Println("committed")
	case readRow:
		if mode == "client overflow" {
			fmt.Print(strings.Repeat("x", guest.OutputLimit+1))
			os.Exit(0)
		}
		row, err := os.ReadFile("row")
		if err != nil {
			os.Exit(21)
		}
		fmt.Println(string(row))
	default:
		os.Exit(22)
	}
	os.Exit(0)
}

func TestProcesses(t *testing.T) {
	t.Setenv("PGHOST", "must-not-reach-the-child")
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	dir := t.TempDir()
	value, err := Create(ctx, inert(t, dir, "create"))
	if err != nil || value == [32]byte{} {
		t.Fatal("create", err)
	}
	if err := Reopen(ctx, inert(t, dir, "reopen"), value); err != nil {
		t.Fatal("reopen", err)
	}
	for _, mode := range []string{"ambiguous", "server overflow", "client overflow"} {
		dir := t.TempDir()
		p := inert(t, dir, mode)
		if v, err := Create(ctx, p); err == nil || v != [32]byte{} || p.running() || ctx.Err() != nil {
			t.Fatal(mode, err)
		}
		_, err := os.Stat(dir + "/row")
		if mode == "ambiguous" && !os.IsNotExist(err) || mode != "ambiguous" && err != nil {
			t.Fatal("wrong stage", mode, err)
		}
	}
}

func TestStartupReply(t *testing.T) {
	for _, mode := range []string{"starting", "starting-extra", "starting-output", "starting-code"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			dir := t.TempDir()
			p := inert(t, dir, mode)
			if err := p.Start(ctx); err != nil {
				t.Fatal(err)
			}
			defer func() {
				stop, release := context.WithTimeout(context.Background(), 3*time.Second)
				defer release()
				if err := p.Stop(stop); err != nil {
					t.Error(err)
				}
			}()
			for {
				if _, err := os.Stat(dir + "/ready"); err == nil {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				case <-time.After(10 * time.Millisecond):
				}
			}
			for _, sql := range []string{identity, writeRow, readRow} {
				got, err := p.PSQL(ctx, []string{"-f", "-"}, sql)
				wantRetry := mode == "starting" && sql == identity
				if err == nil || (err == ErrStarting) != wantRetry || ctx.Err() != nil ||
					got.ExitCode != 0 || got.Stdout != nil || got.Stderr != nil {
					t.Fatalf("expected retry %t, got %v", wantRetry, err)
				}
			}
		})
	}
}

func TestStreamBound(t *testing.T) {
	var s stream
	s.Write(make([]byte, guest.OutputLimit))
	if s.overflow || len(s.data) != guest.OutputLimit {
		t.Fatal("rejected exact limit")
	}
	for range 2 {
		if n, err := s.Write([]byte("excess")); n != 6 || err != nil || !s.overflow || len(s.data) != guest.OutputLimit {
			t.Fatal("did not drain excess within the limit")
		}
	}
}

func TestUnconfirmedStops(t *testing.T) {
	for _, mode := range []string{"early", "hang"} {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		dir := t.TempDir()
		p := inert(t, dir, mode)
		if err := p.Start(ctx); err != nil {
			cancel()
			t.Fatal(err)
		}
		if mode == "early" {
			select {
			case <-p.done:
			case <-ctx.Done():
				t.Error("server did not exit")
			}
			if err := p.Stop(ctx); err == nil {
				t.Error("accepted early exit")
			}
		} else {
			for ctx.Err() == nil {
				if _, err := os.Stat(dir + "/ready"); err == nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			stop, expire := context.WithTimeout(ctx, 100*time.Millisecond)
			if err := p.Stop(stop); !errors.Is(err, context.DeadlineExceeded) {
				t.Error("forced shutdown", err)
			}
			expire()
			select {
			case <-p.done:
			case <-ctx.Done():
				t.Error("server not reaped")
			}
		}
		cancel()
	}
}
