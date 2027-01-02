package main

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
)

func TestCounterBootstrapArgs(t *testing.T) {
	for _, prior := range []string{"0", "37", "9223372036854775807"} {
		mode, got, ok := bootstrapArgs([]string{"pg-counter-app", prior})
		if !ok || mode != "pg-counter-app" || got != prior {
			t.Errorf("counter %q returned %q %q %t", prior, mode, got, ok)
		}
	}
	for _, prior := range []string{"", "-1", "-0", "+1", " 1", "1 ", "00", "01", "1.0", "9223372036854775808"} {
		if _, _, ok := bootstrapArgs([]string{counterApp, prior}); ok {
			t.Errorf("accepted count %q", prior)
		}
	}
	for _, args := range [][]string{nil, {counterApp}, {counterApp, "0", "1"}, {"pg-counter-app:extra", "1"}, {"pg-counter-app:extra"}, {"pg-counter-db"}, {"pg-counter-db", "0"}, {"pg-counter-db", "open", "extra"}, {"pg-counter-db:extra", "create"}, {"pg-session", "0"}, {"job", "0"}} {
		if _, _, ok := bootstrapArgs(args); ok {
			t.Errorf("accepted %q", args)
		}
	}
	for _, name := range []string{"job", "pg-session", "pg-setup", "postgres:initdb", "api:peer", "status:restore", "exit"} {
		if mode, prior, ok := bootstrapArgs([]string{name}); !ok || mode != name || prior != "" {
			t.Errorf("changed arguments for %q", name)
		}
	}
}

// Use the actual child fd numbers without changing the test runner's files.
func TestCounterBootstrapPipes(t *testing.T) {
	if want := os.Getenv("STACKFORK_TEST_COUNTER_PIPES"); want != "" {
		if got := prepareCounterPipes(); got != (want == "accept") {
			t.Fatalf("admitted %t, want %s", got, want)
		}
		if want == "accept" {
			for fd := uintptr(3); fd <= 7; fd++ {
				flags, _, errno := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFD, 0)
				if errno != 0 || (flags&syscall.FD_CLOEXEC != 0) != (fd == 7) {
					t.Fatalf("fd %d flags %x: %v", fd, flags, errno)
				}
			}
		}
		return
	}
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var r, w [5]*os.File
	for i := range r {
		r[i], w[i], err = os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r[i].Close()
		defer w[i].Close()
	}
	run := func(want string, files ...*os.File) {
		t.Helper()
		child := exec.CommandContext(t.Context(), path, "-test.run=^TestCounterBootstrapPipes$")
		child.Env = []string{"STACKFORK_TEST_COUNTER_PIPES=" + want}
		child.ExtraFiles = files
		if out, err := child.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", want, err, out)
		}
	}
	run("accept", r[0], w[1], w[2], r[3], w[4])
	run("reject", w[0], w[1], w[2], r[3])
	run("reject", r[0], r[1], w[2], r[3])
	run("reject", r[0], w[1], r[2], r[3])
	run("reject", r[0], w[1], w[2], w[3])
	run("reject", r[0], w[0], w[2], r[3])
	run("reject", r[0], w[1], w[1], r[3])
	run("reject", r[0], w[1], w[2], r[0])
	run("reject", r[0], w[1], w[2])
}
