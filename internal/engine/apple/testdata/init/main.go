// This disposable init accepts a single connection from the host. It does
// not load a root filesystem, execute commands or create a network device.
package main

import (
	"context"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	if os.Getpid() != 1 {
		panic("guest init only")
	}
	check(os.MkdirAll("/dev", 0755))
	check(syscall.Mount("devtmpfs", "/dev", "devtmpfs", 0, ""))
	con, e := os.OpenFile("/dev/console", os.O_RDWR, 0)
	check(e)
	os.Stdout = con
	os.Stderr = con
	defer func() {
		if e := recover(); e != nil {
			fmt.Println("FAILED", e)
		}
		time.Sleep(200 * time.Millisecond)
		syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
		select {}
	}()
	for _, module := range []string{"virtio-rng", "vsock", "vmw_vsock_virtio_transport_common", "vmw_vsock_virtio_transport"} {
		file, e := os.Open("/" + module + ".ko")
		check(e)
		var params byte
		_, _, errno := syscall.Syscall(syscall.SYS_FINIT_MODULE, file.Fd(), uintptr(unsafe.Pointer(&params)), 0)
		if errno != 0 {
			panic(errno)
		}
		file.Close()
	}
	key, e := os.ReadFile("/boot-key")
	check(e)
	if len(key) != 32 {
		panic("key length")
	}
	check(os.Remove("/boot-key"))
	const afVsock = 40
	fd, e := syscall.Socket(afVsock, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	check(e)
	defer syscall.Close(fd)
	addr := struct {
		Family, Reserved uint16
		Port, CID, Zero  uint32
	}{Family: afVsock, Port: 7251, CID: 0xffffffff}
	_, _, errno := syscall.Syscall(syscall.SYS_BIND, uintptr(fd), uintptr(unsafe.Pointer(&addr)), unsafe.Sizeof(addr))
	if errno != 0 {
		panic(errno)
	}
	check(syscall.Listen(fd, 1))
	fmt.Println("GUEST_LISTENING")
	peer := addr
	size := uint32(unsafe.Sizeof(peer))
	var conn uintptr
	for {
		conn, _, errno = syscall.Syscall6(syscall.SYS_ACCEPT4, uintptr(fd), uintptr(unsafe.Pointer(&peer)), uintptr(unsafe.Pointer(&size)), syscall.SOCK_NONBLOCK|syscall.SOCK_CLOEXEC, 0, 0)
		if errno != syscall.EINTR {
			break
		}
	}
	if errno != 0 {
		panic(errno)
	}
	if size != uint32(unsafe.Sizeof(peer)) || peer.Family != afVsock || peer.CID != 2 {
		syscall.Close(int(conn))
		panic("unexpected peer")
	}
	c := os.NewFile(conn, "vsock")
	fmt.Println("GUEST_ACCEPTED")
	err := control.Serve(context.Background(), c, control.Key(key), func() control.Status {
		var info syscall.Sysinfo_t
		check(syscall.Sysinfo(&info))
		return control.Status{MemoryBytes: (info.Totalram - info.Freeram) * uint64(info.Unit)}
	})
	check(err)
	fmt.Println("GUEST_SHUTDOWN")
}
