// The status job runs as PID 1 in a private root with three pipe pairs.
package main

import (
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
)

func require(ok bool) {
	if !ok {
		os.Exit(77)
	}
}

func pipe(fd uintptr, direction uintptr) *os.File {
	var st syscall.Stat_t
	require(syscall.Fstat(int(fd), &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFIFO)
	flags, _, err := syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETFL, 0)
	require(err == 0 && flags&syscall.O_ACCMODE == direction)
	syscall.CloseOnExec(int(fd))
	return os.NewFile(fd, "status")
}

func main() {
	require(len(os.Args) == 2 && os.Args[0] == "/status")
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
	const root = syscall.MS_RDONLY | syscall.MS_NODEV | syscall.MS_NOSUID
	const data = syscall.MS_NOEXEC | syscall.MS_NODEV | syscall.MS_NOSUID
	require(syscall.Statfs("/", &fs) == nil && fs.Flags&root == root)
	require(syscall.Statfs("/data", &fs) == nil && fs.Type == 0xef53 && fs.Flags&(data|syscall.MS_RDONLY) == data)
	for _, name := range []string{"/volumes", "/run/secrets/sample", "/proc", "/sys", "/dev"} {
		_, err := os.Lstat(name)
		require(os.IsNotExist(err))
	}
	label, err := os.ReadFile("/label")
	require(err == nil && string(label) == "status")

	ready := pipe(3, syscall.O_WRONLY)
	pair := func(fd uintptr) exchange {
		return exchange{pipe(fd, syscall.O_RDONLY), pipe(fd+1, syscall.O_WRONLY)}
	}
	signal.Ignore(syscall.SIGTERM)
	store := buildstatus.Store{Dir: "/data", UID: 1001, GID: 1001}
	serve(os.Args[1], store, ready, pair(4), pair(6), pair(8))
	// The supervisor owns shutdown, including after a cancelled exchange.
	time.Sleep(time.Minute)
	os.Exit(78)
}
