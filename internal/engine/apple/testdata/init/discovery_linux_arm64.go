package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/discovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

type endpoints struct {
	server, client int
	app            service
}

// A socket stays in the network namespace where it was created. Use
// a fresh thread for setup and let Go retire it when the goroutine
// exits still locked. Guest PID 1 never moves its calling thread.
func isolatedLoopback(ip netip.Addr, clients int) endpoints {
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
		pair = endpoints{server, client, newService(server, ip, clients)}
	}()
	out := <-result
	if out.failure != nil {
		panic(out.failure)
	}
	return out.pair
}

// Always use the connected client inside this namespace. FileConn
// duplicates the descriptor, so the resolver owns only its copy.
func (e endpoints) lookup(z *discovery.Zone, label, network string, want netip.Addr) netip.Addr {
	var resolved netip.Addr
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		if network != "udp" {
			return nil, errors.New("unsupported transport")
		}
		fd, err := syscall.Dup(e.client)
		if err != nil {
			return nil, err
		}
		syscall.CloseOnExec(fd)
		f := os.NewFile(uintptr(fd), "guest-dns")
		defer f.Close()
		return net.FileConn(f)
	}}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	type result struct {
		ips []netip.Addr
		err error
	}
	done := make(chan result, 1)
	go func() {
		ips, err := resolver.LookupNetIP(ctx, network, label+".")
		done <- result{ips, err}
	}()
	var packet [1232]byte
	n, peer, err := syscall.Recvfrom(e.server, packet[:], 0)
	check(err)
	// The Go resolver sends one uncompressed label and an empty OPT.
	kind := byte(1)
	if network == "ip6" {
		kind = 28
	}
	end := 13 + len(label)
	if n != end+5+11 || int(packet[12]) != len(label) || string(packet[13:end]) != label || packet[end+2] != kind {
		panic("unexpected resolver question")
	}
	if packet[11] != 1 || packet[n-9] != 41 {
		panic("missing resolver OPT")
	}
	reply := z.Answer(packet[:n])
	if reply == nil {
		panic("no resolver answer")
	}
	if len(reply) < 23 || reply[11] != 1 || reply[len(reply)-9] != 41 {
		panic("missing response OPT")
	}
	if !want.IsValid() {
		rcode := byte(0)
		if network == "ip4" {
			rcode = 3
		}
		if reply[3]&15 != rcode || reply[7] != 0 {
			panic("unexpected negative reply")
		}
	}
	check(syscall.Sendto(e.server, reply, 0, peer))
	select {
	case <-ctx.Done():
		panic("resolver timed out")
	case r := <-done:
		if want.IsValid() {
			check(r.err)
			if len(r.ips) != 1 || r.ips[0] != want {
				panic("wrong resolver result")
			}
			resolved = r.ips[0]
		} else {
			var dns *net.DNSError
			if len(r.ips) != 0 || !errors.As(r.err, &dns) || !dns.IsNotFound {
				panic("invalid negative result")
			}
		}
	}
	// FileConn enabled non-blocking I/O on the shared open file.
	// Restore the timeout behavior of subsequent raw socket checks.
	check(syscall.SetNonblock(e.client, false))
	return resolved
}

func exerciseDiscovery(keep bool, launch probe.Launch, restored bool) *service {
	partial := launch.Mode
	before, err := os.Readlink("/proc/1/ns/net")
	check(err)
	ipA, ipB := netip.MustParseAddr("10.1.0.2"), netip.MustParseAddr("10.2.0.2")
	var clientsA, clientsB int
	if partial == probe.SharedWake {
		clientsA, clientsB = guest.PeerReads, 2
	} else if probe.Shared(partial) {
		clientsA, clientsB = 1, 1
	} else if keep {
		clientsB = 2
	}
	spares := 0
	if restored || probe.Series(partial) {
		spares = seriesSpares
	}
	a, b := isolatedLoopback(ipA, clientsA), isolatedLoopback(ipB, clientsB+spares)
	b.app.spares = b.app.extra[clientsB:]
	b.app.extra = b.app.extra[:clientsB]
	after, err := os.Readlink("/proc/1/ns/net")
	check(err)
	if syscall.Gettid() != 1 || before != after {
		panic("guest leader changed namespace")
	}

	first, err := discovery.New(netip.MustParsePrefix("10.1.0.0/24"), map[string]netip.Addr{"api": ipA, "db": ipA})
	check(err)
	second, err := discovery.New(netip.MustParsePrefix("10.2.0.0/24"), map[string]netip.Addr{"api": ipB})
	check(err)
	a.app.deny(ipB)
	b.app.deny(ipA)
	if partial == probe.SharedWake {
		a.app.peer = make(chan *guest.Probe, 1)
	}
	a.app.verify(a.lookup(first, "api", "ip4", ipA), "first")
	var buffer [1]byte
	if _, _, err := syscall.Recvfrom(b.server, buffer[:], syscall.MSG_DONTWAIT); err != syscall.EAGAIN {
		panic("peer received foreign traffic")
	}
	b.lookup(second, "api", "ip4", ipB)
	a.lookup(first, "db", "ip4", ipA)
	b.lookup(second, "db", "ip4", netip.Addr{})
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
	b.app.mode = partial
	b.app.restored = restored
	// Only the primary listener may send requests to the API job.
	if keep && probe.UsesAPI(partial) {
		b.app.job = &apiSlots{make(chan *guest.Probe, 1), make(chan *guest.Probe, 1)}
	}
	if probe.Shared(partial) {
		b.app.first = &a.app
		if partial == probe.StopProject || partial == probe.StopSeries {
			b.app.pause = &pausedExchange{read: make(chan struct{}), closed: make(chan struct{})}
		}
	} else if partial != probe.Normal && partial != probe.RoundTrip {
		b.app.pause = &pausedExchange{upload: partial == probe.InterruptUpload || partial == probe.UploadClose, read: make(chan struct{}), closed: make(chan struct{})}
	}
	b.app.verify(b.lookup(second, "api", "ip4", ipB), "second")
	b.lookup(second, "api", "ip6", netip.Addr{})
	second.Retire()
	check(syscall.Close(b.server))
	check(syscall.Close(b.client))
	if keep {
		// The primary is the service that survives the first zone's
		// retirement. Only shared launches retain a route to the first.
		b.app.destination, err = launch.Destination(launch.Primary)
		check(err)
		if b.app.first != nil {
			a.app.destination, err = launch.Destination(launch.Peer)
			check(err)
		}
		return &b.app
	}
	return nil
}
