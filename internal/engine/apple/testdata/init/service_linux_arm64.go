package main

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"syscall"
	"time"
	"unsafe"
)

const servicePort = 18080

// Sockets keep the namespace of the thread that created them. Only
// guest init owns these descriptors. No child receives a network handle.
type service struct {
	listener      net.Listener
	client, probe int
}

func newService(fd int, address netip.Addr) service {
	// Add one IPv4 address on the private loopback. No gateway or NIC.
	set := func(op uintptr, ip [4]byte) {
		req := struct {
			name [16]byte
			addr syscall.RawSockaddrInet4
			pad  [8]byte
		}{}
		copy(req.name[:], "lo:api")
		req.addr.Family = syscall.AF_INET
		req.addr.Addr = ip
		_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), op, uintptr(unsafe.Pointer(&req)))
		if errno != 0 {
			panic(errno)
		}
	}
	set(syscall.SIOCSIFADDR, address.As4())
	set(syscall.SIOCSIFNETMASK, [4]byte{255, 255, 255, 255})
	socket := func() int {
		s, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
		check(err)
		check(syscall.SetsockoptTimeval(s, syscall.SOL_SOCKET, syscall.SO_SNDTIMEO, &syscall.Timeval{Sec: 1}))
		return s
	}
	server := socket()
	check(syscall.Bind(server, &syscall.SockaddrInet4{Addr: address.As4(), Port: servicePort}))
	check(syscall.Listen(server, 1))
	file := os.NewFile(uintptr(server), "guest-http")
	ln, err := net.FileListener(file)
	check(file.Close())
	check(err)
	return service{ln, socket(), socket()}
}

func (s service) deny(peer netip.Addr) {
	err := syscall.Connect(s.probe, &syscall.SockaddrInet4{Addr: peer.As4(), Port: servicePort})
	check(syscall.Close(s.probe))
	if !errors.Is(err, syscall.ENETUNREACH) {
		panic("unexpected peer route")
	}
}

func (s service) verify(address netip.Addr, label string) {
	server := &http.Server{
		ReadTimeout: time.Second, WriteTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.Host != "api" || r.RequestURI != "/ready" {
				http.NotFound(w, r)
				return
			}
			io.WriteString(w, label)
		}),
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(s.listener) }()
	check(syscall.Connect(s.client, &syscall.SockaddrInet4{Addr: address.As4(), Port: servicePort}))
	file := os.NewFile(uintptr(s.client), "guest-client")
	c, err := net.FileConn(file)
	check(file.Close())
	check(err)
	check(c.SetDeadline(time.Now().Add(time.Second)))
	request, err := http.NewRequest(http.MethodGet, "http://api/ready", nil)
	check(err)
	request.Close = true
	check(request.Write(c))
	response, err := http.ReadResponse(bufio.NewReader(c), request)
	check(err)
	body, err := io.ReadAll(io.LimitReader(response.Body, 64))
	check(err)
	check(response.Body.Close())
	check(c.Close())
	check(server.Close())
	if !errors.Is(<-done, http.ErrServerClosed) || response.StatusCode != http.StatusOK || string(body) != label {
		panic("incorrect service response")
	}
}
