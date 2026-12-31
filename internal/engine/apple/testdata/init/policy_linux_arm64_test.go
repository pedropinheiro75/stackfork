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
		for _, name := range []string{"fixture", "version"} {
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
	restrictFixture(version)
	// PostgreSQL checks the executable before it handles --version.
	for _, mode := range []uint32{4, 1} { // R_OK, X_OK
		err := syscall.Access(path, mode)
		if version && err != nil || !version && err != syscall.EPERM {
			t.Errorf("access mode %d: %v", mode, err)
		}
	}
	const faccessat2 = 439
	if _, _, errno := syscall.Syscall6(faccessat2, 0, 0, 0, 0, 0, 0); errno != syscall.EPERM {
		t.Errorf("faccessat2: %v", errno)
	}
}
