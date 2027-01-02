package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

func TestCounterMounts(t *testing.T) {
	const code = syscall.MS_RDONLY | syscall.MS_NODEV | syscall.MS_NOSUID
	const data = code | syscall.MS_NOEXEC
	flags := map[string]int64{
		"/": code, "/lib": code, "/usr/lib": code,
		"/usr": data, "/etc": data, "/bin": data,
	}
	statfs := func(dir string, st *syscall.Statfs_t) error {
		bits, ok := flags[dir]
		if !ok {
			return syscall.ENOENT
		}
		st.Flags = bits | syscall.MS_NOATIME
		return nil
	}
	if err := counterMounts(statfs); err != nil {
		t.Fatal(err)
	}
	for dir, original := range flags {
		for _, bit := range []int64{syscall.MS_RDONLY, syscall.MS_NODEV, syscall.MS_NOSUID, syscall.MS_NOEXEC} {
			flags[dir] = original ^ bit
			if err := counterMounts(statfs); err != syscall.EPERM {
				t.Errorf("%s toggled flag %#x: got %v", dir, bit, err)
			}
		}
		delete(flags, dir)
		if err := counterMounts(statfs); err != syscall.ENOENT {
			t.Errorf("missing %s: got %v", dir, err)
		}
		flags[dir] = original
	}
}

type counterRuntime struct {
	scenario, root   string
	started, stopped bool
}

func (r *counterRuntime) Start(context.Context) error {
	r.started = true
	return nil
}

func (r *counterRuntime) PSQL(_ context.Context, _ []string, sql string) (guest.JobResult, error) {
	var out string
	switch {
	case strings.HasPrefix(sql, "SELECT current_setting("):
		out = "170012|postgres|postgres|t\n"
	case r.scenario == "create" && strings.HasPrefix(sql, "CREATE TABLE "):
		out = "0\n"
	case r.scenario != "create" && strings.HasPrefix(sql, "SELECT count(*)"):
		out = "0\n"
	case strings.HasPrefix(sql, "BEGIN;\nINSERT INTO "):
		out = "committed|1\n"
	default:
		return guest.JobResult{}, syscall.EINVAL
	}
	return guest.JobResult{Stdout: []byte(out)}, nil
}

func (r *counterRuntime) Stop(context.Context) error {
	r.stopped = true
	switch r.scenario {
	case "stop":
		return syscall.EIO
	case "lock":
		return os.WriteFile(filepath.Join(r.root, sessionSocket+".lock"), nil, 0600)
	}
	return nil
}

func TestCounterDatabase(t *testing.T) {
	if scenario := os.Getenv("STACKFORK_TEST_COUNTER_DB"); scenario != "" {
		testCounterJob(t, scenario)
		return
	}
	for _, op := range []string{"create", "open"} {
		mode, got, ok := bootstrapArgs([]string{"pg-counter-db", op})
		if !ok || mode != counterDB || got != op {
			t.Fatal(mode, got, ok)
		}
	}
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const zero = "\x00\x00\x00\x00\x00\x00\x00\x00"
	const one = "\x00\x00\x00\x00\x00\x00\x00\x01"
	for _, scenario := range []string{"create", "open", "stop", "lock", "stale", "truncated", "reversed", "alias"} {
		t.Run(scenario, func(t *testing.T) {
			pipe := func() (*os.File, *os.File) {
				r, w, err := os.Pipe()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { r.Close(); w.Close() })
				return r, w
			}
			report, ready := pipe()
			requests, send := pipe()
			receive, replies := pipe()
			child := exec.CommandContext(t.Context(), path, "-test.run=^TestCounterDatabase$")
			child.Env = []string{"STACKFORK_TEST_COUNTER_DB=" + scenario}
			child.ExtraFiles = []*os.File{ready, requests, replies}
			input := "V" + zero + "S" + one
			want := "R" + zero + "A" + one + "D" + one
			var confirmation string
			switch scenario {
			case "create", "open":
				confirmation = "\x01"
			case "stop":
				want = "R" + zero + "A" + one
			case "truncated":
				input, want = "V", "R"+zero
			case "reversed":
				child.ExtraFiles[1] = ready
				want = ""
			case "alias":
				child.ExtraFiles[2] = ready
				want = ""
			case "stale":
				want = ""
			}
			if _, err := send.WriteString(input); err != nil {
				t.Fatal(err)
			}
			send.Close()
			if out, err := child.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			ready.Close()
			replies.Close()
			for file, expected := range map[*os.File]string{report: confirmation, receive: want} {
				if got, err := io.ReadAll(file); err != nil || string(got) != expected {
					t.Fatalf("got %q, %v want %q", got, err, expected)
				}
			}
		})
	}
}

func testCounterJob(t *testing.T, scenario string) {
	ok := prepareDatabasePipes()
	if scenario == "alias" || scenario == "reversed" {
		if ok {
			t.Fatal("accepted invalid pipes")
		}
		return
	}
	if !ok {
		t.Fatal("rejected database pipes")
	}
	for fd := uintptr(3); fd <= 5; fd++ {
		flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0)
		if errno != 0 || flags&syscall.FD_CLOEXEC == 0 {
			t.Fatalf("inheritable fd %d", fd)
		}
	}
	db := &counterRuntime{scenario: scenario, root: t.TempDir()}
	if err := os.MkdirAll(filepath.Join(db.root, sessionDir), 0700); err != nil {
		t.Fatal(err)
	}
	if scenario == "stale" {
		if err := os.Symlink("missing", filepath.Join(db.root, sessionSocket)); err != nil {
			t.Fatal(err)
		}
	}
	op := "open"
	if scenario == "create" {
		op = "create"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	err := serveCounterDatabase(ctx, db, op, db.root)
	success := scenario == "create" || scenario == "open"
	if (err == nil) != success || ctx.Err() != nil || db.started != (scenario != "stale") || db.stopped != db.started {
		t.Fatal(err, ctx.Err(), db)
	}
}
