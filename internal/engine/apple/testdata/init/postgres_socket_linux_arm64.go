package main

import (
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const (
	sessionDir    = "/run/pgtrial"
	sessionSocket = sessionDir + "/.s.PGSQL.5432"
	pendingSocket = sessionSocket + ".pending"
	sessionFlags  = syscall.SOCK_NONBLOCK | syscall.SOCK_CLOEXEC
	sessionStream = syscall.SOCK_STREAM | sessionFlags
)

func checkSessionDir() {
	var st syscall.Stat_t
	check(syscall.Lstat(sessionDir, &st))
	var fs syscall.Statfs_t
	check(syscall.Statfs(sessionDir, &fs))
	const flags = syscall.MS_NOEXEC | syscall.MS_NOSUID | syscall.MS_NODEV
	if st.Mode != syscall.S_IFDIR|0700 || st.Uid != 1001 || st.Gid != 1001 ||
		fs.Type != 0x01021994 || fs.Flags&flags != flags || fs.Flags&syscall.MS_RDONLY != 0 {
		panic("unexpected session directory")
	}
	for _, name := range []string{sessionSocket, pendingSocket} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			panic("session socket remains")
		}
	}
}

func sessionPeer(fd int) *os.File {
	peer, err := syscall.GetsockoptUcred(fd, syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	check(err)
	if peer.Uid != 1001 || peer.Gid != 1001 || peer.Pid <= 1 || int(peer.Pid) == os.Getpid() {
		panic("unexpected session peer")
	}
	f := os.NewFile(uintptr(fd), sessionSocket)
	check(f.SetDeadline(time.Now().Add(time.Second)))
	return f
}

// Only the stand-in server reads and writes the synthetic row. Each
// client makes one request on a fresh connection. This is not SQL.
func serveSessionClient(fd int) {
	f := sessionPeer(fd)
	defer f.Close()
	var op [1]byte
	_, err := io.ReadFull(f, op[:])
	check(err)
	var reply string
	switch op[0] {
	case 'I':
		reply = "170012|postgres|postgres|t"
	case 'W':
		var value [64]byte
		_, err = io.ReadFull(f, value[:])
		check(err)
		sessionMarker(sessionRow, string(value[:]))
		reply = "committed"
	case 'R':
		row, err := os.ReadFile(sessionRow)
		check(err)
		reply = string(row)
	default:
		panic("unexpected session request")
	}
	_, err = f.WriteString(reply + "\n")
	check(err)
}

func serveSession() {
	checkSessionDir()
	fd, err := syscall.Socket(syscall.AF_UNIX, sessionStream, 0)
	check(err)
	listener := os.NewFile(uintptr(fd), sessionSocket)
	defer listener.Close()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	defer signal.Stop(stop)
	// Publish only a listening socket. The readiness retry handles ENOENT.
	check(syscall.Bind(fd, &syscall.SockaddrUnix{Name: pendingSocket}))
	check(syscall.Listen(fd, 1))
	check(os.Rename(pendingSocket, sessionSocket))
	raw, err := listener.SyscallConn()
	check(err)
	check(listener.SetReadDeadline(time.Now().Add(6 * time.Second)))
	stopping := make(chan struct{})
	go func() {
		<-stop
		close(stopping)
		check(listener.SetReadDeadline(time.Now()))
	}()
	for {
		var client int
		var acceptErr error
		err := raw.Read(func(fd uintptr) bool {
			for {
				client, _, acceptErr = syscall.Accept4(int(fd), sessionFlags)
				if acceptErr != syscall.EINTR {
					return acceptErr != syscall.EAGAIN
				}
			}
		})
		if errors.Is(err, os.ErrDeadlineExceeded) {
			select {
			case <-stopping:
				check(os.Remove(sessionSocket))
				return
			default:
				panic("missing server stop")
			}
		}
		check(err)
		check(acceptErr)
		serveSessionClient(client)
	}
}
