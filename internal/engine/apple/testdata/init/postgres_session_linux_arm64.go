package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/pgtrial"
)

const (
	sessionReady = "/data/session-ready"
	sessionRow   = "/data/session-row"
)

// Run two independent stand-ins within one leased job. Only this
// namespace init can acknowledge the complete trial to the supervisor.
func runSessionProbe() {
	syscall.CloseOnExec(3)
	checkPrivateNull(true)
	checkSecret(false)
	assertSharedMemoryDenied()
	const flags = syscall.WEXITED | syscall.WNOWAIT
	for _, args := range [][2]uintptr{{0, flags}, {1<<32 | 1, flags}, {1, syscall.WEXITED}, {1, 1<<32 | flags}} {
		if _, _, errno := syscall.Syscall6(syscall.SYS_WAITID, args[0], 2, 0, args[1], 0, 0); errno != syscall.EPERM {
			panic("unexpected session wait policy")
		}
	}
	for _, path := range []string{sessionReady, sessionRow} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			panic("stale session marker")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	launch := func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/init", append([]string{"pg-session-child", name}, args...)...)
	}
	value, err := pgtrial.Create(ctx, pgtrial.NewProcesses(launch))
	check(err)
	check(pgtrial.Reopen(ctx, pgtrial.NewProcesses(launch), value))
	if _, err := os.Lstat(sessionReady); !os.IsNotExist(err) {
		panic("server marker remains")
	}
	check(os.Remove(sessionRow))
	var status syscall.WaitStatus
	if _, err := syscall.Wait4(-1, &status, 0, nil); err != syscall.ECHILD {
		panic("session child remains")
	}
	_, err = syscall.Write(3, []byte{1})
	check(err)
}

func sessionMarker(path, value string) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	check(err)
	_, err = file.WriteString(value)
	check(err)
	check(file.Close())
}

// The program name selects a simulation. It is never executed.
func sessionChild(name string, args []string) {
	if os.Getpid() <= 1 || os.Getppid() != 1 || os.Getuid() != 1001 || os.Getgid() != 1001 || readyPipe(3) {
		panic("unexpected session child")
	}
	assertEmptyBounds()
	assertFixturePolicy()
	const bin = "/usr/lib/postgresql/17/bin/"
	if name == bin+"postgres" {
		if !slices.Equal(args, []string{"-D", "/data/cluster", "-c", "listen_addresses=", "-k", "/run/pgtrial", "-p", "5432"}) {
			panic("unexpected server arguments")
		}
		stop := make(chan os.Signal, 1)
		signal.Notify(stop, os.Interrupt)
		sessionMarker(sessionReady, "ready")
		select {
		case <-stop:
			check(os.Remove(sessionReady))
		case <-time.After(6 * time.Second):
			panic("missing server stop")
		}
		return
	}

	client := []string{"-X", "-w", "-qAt", "-h", "/run/pgtrial", "-p", "5432", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-f", "-"}
	if name != bin+"psql" || len(args) < len(client) || !slices.Equal(args[:len(client)], client) {
		panic("unexpected client")
	}
	extra := args[len(client):]
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 512))
	check(err)
	if _, err := os.Lstat(sessionReady); os.IsNotExist(err) {
		fmt.Fprint(os.Stderr, "psql: error: connection to server on socket \"/run/pgtrial/.s.PGSQL.5432\" failed: No such file or directory\n"+
			"\tIs the server running locally and accepting connections on that socket?\n")
		os.Exit(2)
	} else {
		check(err)
	}
	switch {
	case len(extra) == 0 && strings.HasPrefix(string(input), "SELECT current_setting("):
		fmt.Println("170012|postgres|postgres|t")
	case len(extra) == 2 && extra[0] == "-v" && strings.HasPrefix(string(input), "BEGIN;\n"):
		value, ok := strings.CutPrefix(extra[1], "probe=")
		if !ok || len(value) != 64 {
			panic("missing trial value")
		}
		_, err := hex.DecodeString(value)
		check(err)
		sessionMarker(sessionRow, value)
		fmt.Println("committed")
	case len(extra) == 0 && string(input) == "SELECT value FROM public.stackfork_probe;\n":
		row, err := os.ReadFile(sessionRow)
		check(err)
		fmt.Println(string(row))
	default:
		panic("unexpected session input")
	}
}
