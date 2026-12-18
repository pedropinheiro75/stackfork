package main

import (
	"bytes"
	"net/netip"
	"os"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/pedropinheiro75/stackfork/internal/engine/discovery"
)

type endpoints struct {
	server, client int
}

// A socket stays in the network namespace where it was created. Use
// a fresh thread for setup and let Go retire it when the goroutine
// exits still locked. Guest PID 1 never moves its calling thread.
func isolatedLoopback() endpoints {
	type setup struct {
		pair    endpoints
		failure any
	}
	result := make(chan setup, 1)
	go func() {
		runtime.LockOSThread()
		var pair endpoints
		defer func() { result <- setup{pair, recover()} }()
		if syscall.Gettid() == 1 {
			panic("network setup on guest leader")
		}
		check(syscall.Unshare(syscall.CLONE_NEWNET))
		open := func() int {
			fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
			check(err)
			timeout := syscall.Timeval{Sec: 1}
			check(syscall.SetsockoptTimeval(fd, syscall.SOL_SOCKET, syscall.SO_RCVTIMEO, &timeout))
			return fd
		}
		server := open()
		// Linux arm64 struct ifreq with the interface name and flags.
		req := struct {
			Name  [16]byte
			Flags uint16
			Pad   [22]byte
		}{}
		copy(req.Name[:], "lo")
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(server), syscall.SIOCGIFFLAGS, uintptr(unsafe.Pointer(&req)))
		if errno != 0 {
			panic(errno)
		}
		req.Flags |= syscall.IFF_UP
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, uintptr(server), syscall.SIOCSIFFLAGS, uintptr(unsafe.Pointer(&req)))
		if errno != 0 {
			panic(errno)
		}
		addr := &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}, Port: 1053}
		check(syscall.Bind(server, addr))
		client := open()
		check(syscall.Connect(client, addr))
		pair = endpoints{server, client}
	}()
	out := <-result
	if out.failure != nil {
		panic(out.failure)
	}
	return out.pair
}

func (e endpoints) lookup(z *discovery.Zone, label string, want netip.Addr) {
	q := []byte{0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 1, byte(len(label))}
	q = append(q, label...)
	q = append(q, 0, 0, 1, 0, 1)
	// Empty EDNS0 record, as sent by the Go resolver.
	q = append(q, 0, 0, 41, 4, 208, 0, 0, 0, 0, 0, 0)
	check(syscall.Sendto(e.client, q, 0, nil))
	var packet [512]byte
	n, peer, err := syscall.Recvfrom(e.server, packet[:], 0)
	check(err)
	if !bytes.Equal(packet[:n], q) {
		panic("wrong service question")
	}
	reply := z.Answer(packet[:n])
	if reply == nil {
		panic("missing service reply")
	}
	check(syscall.Sendto(e.server, reply, 0, peer))
	n, _, err = syscall.Recvfrom(e.client, packet[:], 0)
	check(err)
	if !bytes.Equal(packet[:n], reply) {
		panic("wrong service reply")
	}
	if !want.IsValid() {
		if len(reply) != len(q) || reply[3] != 3 {
			panic("foreign service visible")
		}
	} else if len(reply) != len(q)+16 || !bytes.Equal(reply[len(reply)-15:len(reply)-11], want.AsSlice()) {
		panic("wrong service address")
	}
}

func exerciseDiscovery() {
	before, err := os.Readlink("/proc/1/ns/net")
	check(err)
	a, b := isolatedLoopback(), isolatedLoopback()
	after, err := os.Readlink("/proc/1/ns/net")
	check(err)
	if syscall.Gettid() != 1 || before != after {
		panic("guest leader changed namespace")
	}
	ipA, ipB := netip.MustParseAddr("10.1.0.2"), netip.MustParseAddr("10.2.0.2")
	first, err := discovery.New(netip.MustParsePrefix("10.1.0.0/24"), map[string]netip.Addr{"api": ipA, "db": ipA})
	check(err)
	second, err := discovery.New(netip.MustParsePrefix("10.2.0.0/24"), map[string]netip.Addr{"api": ipB})
	check(err)
	a.lookup(first, "api", ipA)
	var probe [1]byte
	if _, _, err := syscall.Recvfrom(b.server, probe[:], syscall.MSG_DONTWAIT); err != syscall.EAGAIN {
		panic("peer received foreign traffic")
	}
	b.lookup(second, "api", ipB)
	a.lookup(first, "db", ipA)
	b.lookup(second, "db", netip.Addr{})
	first.Retire()
	check(syscall.Close(a.server))
	// With no listener left in A, a connected UDP client must get a
	// local port-unreachable error even while B serves the same port.
	check(syscall.Sendto(a.client, []byte{0}, 0, nil))
	var buf [1]byte
	if _, _, err := syscall.Recvfrom(a.client, buf[:], 0); err != syscall.ECONNREFUSED {
		panic("unexpected response from retired listener")
	}
	check(syscall.Close(a.client))
	b.lookup(second, "api", ipB)
	second.Retire()
	check(syscall.Close(b.server))
	check(syscall.Close(b.client))
}
