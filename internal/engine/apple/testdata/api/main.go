// The trusted API fixture runs as PID 1 in a private job root.
// Each pair of anonymous pipes carries a single bounded exchange.
package main

import (
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func require(ok bool) {
	if !ok {
		os.Exit(77)
	}
}

func pipe(fd uintptr, direction uintptr) {
	var st syscall.Stat_t
	require(syscall.Fstat(int(fd), &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFIFO)
	flags, _, err := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFL, 0)
	require(err == 0 && flags&syscall.O_ACCMODE == direction)
	syscall.CloseOnExec(int(fd))
}

func main() {
	require(len(os.Args) == 1 && os.Args[0] == "/api")
	env := os.Environ()
	require(len(env) == 1 && env[0] == "GOMAXPROCS=1")
	require(os.Getpid() == 1 && os.Getppid() == 0 && os.Getuid() == 1001 && os.Getgid() == 1001)
	groups, err := os.Getgroups()
	require(err == nil && len(groups) == 0)
	mode, _, errno := syscall.Syscall(syscall.SYS_PRCTL, syscall.PR_GET_SECCOMP, 0, 0)
	require(errno == 0 && mode == 2)
	for bit := uintptr(0); bit <= 40; bit++ {
		value, _, err := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, syscall.PR_CAPBSET_READ, bit, 0, 0, 0, 0)
		require(err == 0 && value == 0)
	}
	var fs syscall.Statfs_t
	const flags = syscall.MS_RDONLY | syscall.MS_NODEV | syscall.MS_NOSUID
	require(syscall.Statfs("/", &fs) == nil && fs.Flags&flags == flags)
	for _, name := range []string{"/data", "/run/secrets/sample", "/proc", "/sys", "/dev"} {
		_, err := os.Lstat(name)
		require(os.IsNotExist(err))
	}
	pipe(3, syscall.O_WRONLY)
	pipe(4, syscall.O_RDONLY)
	pipe(5, syscall.O_WRONLY)
	pipe(6, syscall.O_RDONLY)
	pipe(7, syscall.O_WRONLY)
	pipe(8, syscall.O_RDONLY)
	pipe(9, syscall.O_WRONLY)
	signal.Ignore(syscall.SIGTERM)
	_, err = syscall.Write(3, []byte{1})
	require(err == nil)
	// Check the same request path before accepting either client.
	answer(8)
	go answer(4)
	answer(6)
	time.Sleep(time.Minute)
	os.Exit(78)
}

func answer(fd uintptr) {
	input := os.NewFile(fd, "request")
	output := os.NewFile(fd+1, "response")
	token, err := io.ReadAll(io.LimitReader(input, 33))
	require(input.Close() == nil && err == nil)
	// A canceled exchange can close either pipe before the job replies.
	if len(token) == 0 {
		require(output.Close() == nil)
		return
	}
	require(len(token) == 32)
	_, err = hex.DecodeString(string(token))
	require(err == nil)
	label, err := os.ReadFile("/label")
	require(err == nil && string(label) == "api")
	_, err = output.Write(append(append(label, ':'), token...))
	require(output.Close() == nil && (err == nil || errors.Is(err, syscall.EPIPE)))
}
