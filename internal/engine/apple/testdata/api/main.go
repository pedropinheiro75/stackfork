// The trusted API fixture runs as PID 1 in a private job root.
// Its only input is a bounded token on an anonymous pipe.
package main

import (
	"encoding/hex"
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
	signal.Ignore(syscall.SIGTERM)
	_, err = syscall.Write(3, []byte{1})
	require(err == nil)
	input := os.NewFile(4, "request")
	output := os.NewFile(5, "response")
	token, err := io.ReadAll(io.LimitReader(input, 33))
	require(input.Close() == nil && err == nil && len(token) == 32)
	_, err = hex.DecodeString(string(token))
	require(err == nil)
	label, err := os.ReadFile("/label")
	require(err == nil && string(label) == "api")
	_, err = output.Write(append(append(label, ':'), token...))
	require(output.Close() == nil && err == nil)
	time.Sleep(time.Minute)
	os.Exit(78)
}
