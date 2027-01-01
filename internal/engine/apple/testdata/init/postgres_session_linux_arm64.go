package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/pgtrial"
)

const sessionRow = "/data/session-row"

// The host builds a separate reader. A missing row must never select a write.
var sessionAction = "write"

// Run independent stand-ins within one leased job. Only this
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
	checkSessionDir()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	launch := func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/init", append([]string{"pg-session-child", name}, args...)...)
	}
	attempt := pgtrial.NewProcesses(launch)
	var value [32]byte
	var err error
	switch sessionAction {
	case "write":
		if _, err := os.Lstat(sessionRow); !os.IsNotExist(err) {
			panic("stale session row")
		}
		err = pgtrial.CheckIdentity(ctx, attempt)
		if err == nil {
			checkSessionDir()
			if _, err := os.Lstat(sessionRow); !os.IsNotExist(err) {
				panic("unexpected row after identity check")
			}
			attempt = pgtrial.NewProcesses(launch)
			value, err = pgtrial.Create(ctx, attempt)
		}
		if err == nil {
			attempt = pgtrial.NewProcesses(launch)
			err = pgtrial.Reopen(ctx, attempt, value)
		}
	case "read":
		value, err = pgtrial.Read(ctx, attempt)
	default:
		panic("unknown session action")
	}
	if err != nil {
		// One atomic pipe write. The supervisor still requires byte 1
		// and a clean exit to accept a job.
		record := append([]byte{sessionFailure}, attempt.Diagnostic(err)...)
		n, writeErr := syscall.Write(3, record)
		check(writeErr)
		if n != len(record) {
			panic("short failure record")
		}
		os.Exit(1)
	}
	checkSessionDir()
	if sessionAction == "read" {
		check(os.Remove(sessionRow))
		syncDir("/data")
		if _, err := os.Lstat(sessionRow); !os.IsNotExist(err) {
			panic("session row remains")
		}
	}
	var status syscall.WaitStatus
	if _, err := syscall.Wait4(-1, &status, 0, nil); err != syscall.ECHILD {
		panic("session child remains")
	}
	digest := sha256.Sum256(value[:])
	n, err := syscall.Write(3, append([]byte{1}, digest[:]...))
	check(err)
	if n != 1+len(digest) {
		panic("short session reply")
	}
}

func sessionMarker(path, value string) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	check(err)
	_, err = file.WriteString(value)
	check(err)
	check(file.Sync())
	check(file.Close())
	syncDir("/data")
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
		serveSession()
		return
	}

	client := []string{"-X", "-w", "-qAt", "-h", "/run/pgtrial", "-p", "5432", "-U", "postgres", "-d", "postgres", "-v", "ON_ERROR_STOP=1", "-f", "-"}
	if name != bin+"psql" || len(args) < len(client) || !slices.Equal(args[:len(client)], client) {
		panic("unexpected client")
	}
	extra := args[len(client):]
	input, err := io.ReadAll(io.LimitReader(os.Stdin, 512))
	check(err)
	fd, err := syscall.Socket(syscall.AF_UNIX, sessionStream, 0)
	check(err)
	if err := syscall.Connect(fd, &syscall.SockaddrUnix{Name: sessionSocket}); err == syscall.ENOENT {
		fmt.Fprint(os.Stderr, "psql: error: connection to server on socket \"/run/pgtrial/.s.PGSQL.5432\" failed: No such file or directory\n"+
			"\tIs the server running locally and accepting connections on that socket?\n")
		os.Exit(2)
	} else {
		check(err)
	}
	f := sessionPeer(fd)
	defer f.Close()
	var request string
	switch {
	case len(extra) == 0 && strings.HasPrefix(string(input), "SELECT current_setting("):
		request = "I"
	case sessionAction == "write" && len(extra) == 2 && extra[0] == "-v" && strings.HasPrefix(string(input), "BEGIN;\n"):
		value, ok := strings.CutPrefix(extra[1], "probe=")
		if !ok || len(value) != 64 {
			panic("missing trial value")
		}
		_, err := hex.DecodeString(value)
		check(err)
		request = "W" + value
	case len(extra) == 0 && string(input) == "SELECT value FROM public.stackfork_probe;\n":
		request = "R"
	default:
		panic("unexpected session input")
	}
	_, err = f.WriteString(request)
	check(err)
	reply, err := io.ReadAll(io.LimitReader(f, 66))
	check(err)
	_, err = os.Stdout.Write(reply)
	check(err)
}
