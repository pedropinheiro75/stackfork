// The trusted API fixture runs as PID 1 in a private job root.
// The peer and restored checkout have bounded read-only exchanges.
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
	require(os.Args[0] == "/api")
	peer := len(os.Args) == 2 && os.Args[1] == "api:peer"
	checkout := len(os.Args) == 2 && !peer
	restored := checkout && os.Args[1] == "api:restore"
	partial := checkout && os.Args[1] == "api:partial"
	require(len(os.Args) == 1 || peer || (checkout && (os.Args[1] == "api:create" || partial || restored || os.Args[1] == "api:resume")))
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
	for _, name := range []string{"/volumes", "/run/secrets/sample", "/proc", "/sys", "/dev"} {
		_, err := os.Lstat(name)
		require(os.IsNotExist(err))
	}
	// Capture the previous value before either client can replace it.
	previous := ""
	if checkout {
		const dataFlags = syscall.MS_NOEXEC | syscall.MS_NODEV | syscall.MS_NOSUID
		require(syscall.Statfs("/data", &fs) == nil && fs.Type == 0xef53 && fs.Flags&(dataFlags|syscall.MS_RDONLY) == dataFlags)
		if restored || os.Args[1] == "api:resume" {
			previous = readValue()
			discardPending()
		} else {
			for _, name := range []string{valuePath, pendingPath} {
				_, err := os.Lstat(name)
				require(os.IsNotExist(err))
			}
		}
	} else {
		_, err := os.Lstat("/data")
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
	answer(8, false, "")
	if partial {
		// Complete the first exchange, then leave a second replacement
		// unfinished. The host cannot stop the VM until slot 2 replies.
		answer(4, true, "")
		stageValue([]byte("01234567"))
		syncDataDir()
	} else {
		go answer(4, checkout, "")
	}
	if peer {
		answerReads("", 5)
	} else if restored {
		answerReads(previous, 32)
	} else {
		answer(6, false, previous)
	}
	time.Sleep(time.Minute)
	os.Exit(78)
}

// The standalone binary has no imports from the supervisor. Match
// guest.PeerReads or guest.RestoredReads and require EOF on the last frame.
func answerReads(previous string, count int) {
	input, output := os.NewFile(6, "reads"), os.NewFile(7, "replies")
	defer input.Close()
	defer output.Close()
	var token [32]byte
	for i := range count {
		_, err := io.ReadFull(input, token[:])
		if err == io.EOF {
			return
		}
		require(err == nil)
		if i == count-1 {
			var extra [1]byte
			n, err := input.Read(extra[:])
			require(n == 0 && err == io.EOF)
		}
		if !reply(output, token[:], false, previous, previous == "") {
			return
		}
	}
}

func answer(fd uintptr, save bool, previous string) {
	input := os.NewFile(fd, "request")
	output := os.NewFile(fd+1, "response")
	token, err := io.ReadAll(io.LimitReader(input, 33))
	require(input.Close() == nil && err == nil)
	// A canceled exchange can close either pipe before the job replies.
	if len(token) == 0 {
		require(output.Close() == nil)
		return
	}
	reply(output, token, save, previous, false)
	require(output.Close() == nil)
}

func reply(output *os.File, token []byte, save bool, previous string, peer bool) bool {
	require(len(token) == 32)
	_, err := hex.DecodeString(string(token))
	require(err == nil)
	label, err := os.ReadFile("/label")
	require(err == nil && string(label) == "api")
	if save {
		storeValue(token)
	}
	reply := string(label) + ":" + string(token)
	if peer {
		reply = "peer:" + string(token)
	}
	if previous != "" {
		reply += ":" + previous
	}
	_, err = output.WriteString(reply)
	require(err == nil || errors.Is(err, syscall.EPIPE))
	return err == nil
}

const (
	valuePath   = "/data/value"
	pendingPath = "/data/pending"
)

func privateFile(st *syscall.Stat_t) bool {
	return st.Mode == syscall.S_IFREG|0600 && st.Uid == 1001 && st.Gid == 1001 && st.Nlink == 1
}

// The job holds the only volume lease and has not started serving yet.
// Only the renamed file is authoritative, even after a full staging write.
func discardPending() {
	var st syscall.Stat_t
	err := syscall.Lstat(pendingPath, &st)
	if err == syscall.ENOENT {
		return
	}
	require(err == nil && privateFile(&st) && st.Size >= 0 && st.Size <= 32)
	require(syscall.Unlink(pendingPath) == nil)
	syncDataDir()
}

func readValue() string {
	f, err := os.OpenFile(valuePath, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	require(err == nil)
	var st syscall.Stat_t
	require(syscall.Fstat(int(f.Fd()), &st) == nil && privateFile(&st) && st.Size == 32)
	data, err := io.ReadAll(io.LimitReader(f, 33))
	require(f.Close() == nil && err == nil && len(data) == 32)
	_, err = hex.DecodeString(string(data))
	require(err == nil)
	return string(data)
}

func stageValue(token []byte) {
	f, err := os.OpenFile(pendingPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	require(err == nil)
	n, err := f.Write(token)
	require(err == nil && n == len(token) && f.Sync() == nil && f.Close() == nil)
}

func syncDataDir() {
	dir, err := os.Open("/data")
	require(err == nil && dir.Sync() == nil && dir.Close() == nil)
}

// Acknowledge the first request only after the replacement is durable.
func storeValue(token []byte) {
	stageValue(token)
	require(os.Rename(pendingPath, valuePath) == nil)
	syncDataDir()
	require(readValue() == string(token))
}
