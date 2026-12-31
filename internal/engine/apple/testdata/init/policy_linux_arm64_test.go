package main

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
)

// Seccomp applies to every thread. Keep each profile in a separate process.
func TestVersionPermissions(t *testing.T) {
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	profile := os.Getenv("STACKFORK_TEST_SECCOMP")
	if profile == "" {
		for _, name := range []string{"fixture", "version", "pg-setup", "pg-setup:extra", "postgres:initdb", "postgres:initdb:extra", "pg-a-create", "pg-b-reopen", "pg-a-create:extra"} {
			child := exec.CommandContext(t.Context(), path, "-test.run=^TestVersionPermissions$")
			child.Env = []string{"STACKFORK_TEST_SECCOMP=" + name}
			if out, err := child.CombinedOutput(); err != nil {
				t.Errorf("%s: %v\n%s", name, err, out)
			}
		}
		return
	}

	if _, _, errno := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, syscall.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0, 0); errno != 0 {
		t.Fatal(errno)
	}
	version := profile == "version"
	mode := profile
	if version {
		mode = "postgres:version"
	}
	restrictFixture(mode)
	initdb := mode == "postgres:initdb"
	want := syscall.EPERM
	if initdb || mode == "pg-setup" {
		want = syscall.ECHILD
	}
	if _, err := syscall.Wait4(-1, nil, 0, nil); err != want {
		t.Errorf("wait4: %v, want %v", err, want)
	}
	if _, err := syscall.Wait4(-1, nil, syscall.WNOHANG, nil); err != syscall.EPERM {
		t.Errorf("wait4 with flags: %v", err)
	}
	want = syscall.EPERM
	if initdb {
		want = syscall.ENOSYS
	}
	if _, _, errno := syscall.Syscall(clone3, 0, 0, 0); errno != want {
		t.Errorf("clone3: %v, want %v", errno, want)
	}
	// Invalid arguments keep these calls harmless even if the filter regresses.
	denied := func(nr, arg, flags uintptr) {
		t.Helper()
		if _, _, errno := syscall.Syscall(nr, ^uintptr(0), arg, flags); errno != syscall.EPERM {
			t.Errorf("syscall %d with %x, %x: %v", nr, arg, flags, errno)
		}
	}
	denied(syscall.SYS_SHMGET, 0, 0)
	denied(syscall.SYS_SHMAT, 0, 0100000) // SHM_EXEC
	denied(syscall.SYS_SHMAT, 0, 1<<32)
	denied(syscall.SYS_SHMCTL, 1, 0)
	denied(syscall.SYS_SHMCTL, 1<<32, 0)
	if !initdb && profile != "pg-a-create" && profile != "pg-b-reopen" {
		denied(syscall.SYS_SHMGET, 0, segmentFlags)
		denied(syscall.SYS_SHMAT, 0, 0)
		denied(syscall.SYS_SHMDT, 0, 0)
		denied(syscall.SYS_SHMCTL, 0, 0)
	}
	// PostgreSQL checks the executable before it handles --version.
	for _, mode := range []uint32{4, 1} { // R_OK, X_OK
		err := syscall.Access(path, mode)
		if (version || initdb) && err != nil || !(version || initdb) && err != syscall.EPERM {
			t.Errorf("access mode %d: %v", mode, err)
		}
	}
	const faccessat2 = 439
	if _, _, errno := syscall.Syscall6(faccessat2, 0, 0, 0, 0, 0, 0); errno != syscall.EPERM {
		t.Errorf("faccessat2: %v", errno)
	}
}
