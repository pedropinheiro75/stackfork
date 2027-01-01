// The diskless counter runs as PID 1 in a separate trusted guest job.
package main

import (
	"context"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/pgtrial"
)

func require(ok bool) {
	if !ok {
		os.Exit(77)
	}
}

func main() {
	require(len(os.Args) == 2 && os.Args[0] == "/visitapp")
	prior, err := strconv.ParseInt(os.Args[1], 10, 64)
	require(err == nil && prior >= 0 && strconv.FormatInt(prior, 10) == os.Args[1])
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
	for _, name := range []string{"/data", "/volumes", "/run", "/proc", "/sys", "/dev", "/visit-key"} {
		_, err := os.Lstat(name)
		require(os.IsNotExist(err))
	}
	var pipes [4]*os.File
	var ids [4]uint64
	for i, dir := range []uintptr{syscall.O_RDONLY, syscall.O_WRONLY, syscall.O_WRONLY, syscall.O_RDONLY} {
		fd := 3 + i
		var st syscall.Stat_t
		require(syscall.Fstat(fd, &st) == nil && st.Mode&syscall.S_IFMT == syscall.S_IFIFO)
		for _, other := range ids[:i] {
			require(st.Ino != other)
		}
		ids[i] = st.Ino
		flags, _, err := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
		require(err == 0 && flags&syscall.O_ACCMODE == dir)
		syscall.CloseOnExec(fd)
		require(syscall.SetNonblock(fd, true) == nil)
		pipes[i] = os.NewFile(uintptr(fd), "visits")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 16*time.Second)
	defer cancel()
	require(pgtrial.RunVisitApp(ctx, prior, pipes[0], pipes[1], pipes[2], pipes[3]) == nil)
}
