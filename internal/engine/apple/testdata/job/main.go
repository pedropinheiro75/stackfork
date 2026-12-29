// The one-shot job runs as PID 1 in a private, read-only root. It writes
// fixed bytes to its two output pipes and exits with its own status.
package main

import (
	"os"
	"runtime"
	"strconv"
	"syscall"
)

const (
	exitCode = 43
	first    = 100_000 // Larger than a pipe, so both must be read at once.
	outSize  = 3<<16 + 7
	errSize  = 2<<16 + 5
)

func require(ok bool) {
	if !ok {
		os.Exit(77)
	}
}

func pipe(fd int) uint64 {
	var st syscall.Stat_t
	require(syscall.Fstat(fd, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFIFO)
	flags, _, err := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
	require(err == 0 && flags&syscall.O_ACCMODE == syscall.O_WRONLY)
	return st.Ino
}

func checkRoot() {
	require(len(os.Args) == 1 && os.Args[0] == "/job")
	env := os.Environ()
	require(len(env) == 1 && env[0] == "GOMAXPROCS=1")
	require(os.Getpid() == 1 && os.Getppid() == 0 && os.Getuid() == 1001 && os.Getgid() == 1001)
	require(os.Geteuid() == 1001 && os.Getegid() == 1001)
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
	for _, name := range []string{"/api", "/status", "/sample", "/data", "/volumes", "/run", "/proc", "/sys", "/dev"} {
		_, err := os.Lstat(name)
		require(os.IsNotExist(err))
	}
}

func checkStreams() {
	var st syscall.Stat_t
	require(syscall.Fstat(0, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFCHR && st.Rdev == 0x103)
	n, err := syscall.Read(0, make([]byte, 1))
	require(n == 0 && err == nil)
	stdout, stderr, ready := pipe(1), pipe(2), pipe(3)
	require(stdout != stderr && stdout != ready && stderr != ready)
}

// fill continues a simple generator, so the bytes cover every value and
// the host can compute them again.
func fill(data []byte, seed uint32) {
	for i := range data {
		seed = seed*1664525 + 1013904223
		data[i] = byte(seed >> 24)
	}
}

func write(file *os.File, data []byte) {
	if n, err := file.Write(data); err != nil || n != len(data) {
		os.Exit(78)
	}
}

func main() {
	checkRoot()
	checkStreams()
	stdout, stderr := make([]byte, outSize), make([]byte, errSize)
	fill(stdout, 1)
	fill(stderr, 2)
	// Replace the start with values read from the running process.
	copy(stdout, runtime.GOOS+"/"+runtime.GOARCH+" pid "+strconv.Itoa(os.Getpid())+" uid "+strconv.Itoa(os.Getuid())+"\n")
	n, err := syscall.Write(3, []byte{1})
	require(n == 1 && err == nil && syscall.Close(3) == nil)
	write(os.Stdout, stdout[:first])
	write(os.Stderr, stderr[:first])
	write(os.Stdout, stdout[first:])
	write(os.Stderr, stderr[first:])
	os.Exit(exitCode)
}
