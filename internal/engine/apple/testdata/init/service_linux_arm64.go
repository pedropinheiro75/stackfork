package main

import (
	"bufio"
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

const servicePort = 18080

type apiSlots [2]chan *guest.Probe

var errDestination = errors.New("guest service destination denied")

// Sockets keep the namespace of the thread that created them. Only
// guest init owns these descriptors. No child receives a network handle.
type service struct {
	job           *apiSlots
	peer          chan *guest.Probe
	restored      bool
	readWake      bool
	warm          bool
	session       bool
	destination   probe.Destination
	first         *service
	mode          byte
	pause         *pausedExchange
	listener      net.Listener
	client, probe int
	extra, spares []int
	address       netip.Addr
	server        *http.Server
	done          chan error
}

func newService(fd int, address netip.Addr, clients int) service {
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
	s := service{listener: ln, client: socket(), probe: socket()}
	for range clients {
		s.extra = append(s.extra, socket())
	}
	return s
}

func (s service) deny(peer netip.Addr) {
	err := syscall.Connect(s.probe, &syscall.SockaddrInet4{Addr: peer.As4(), Port: servicePort})
	check(syscall.Close(s.probe))
	if !errors.Is(err, syscall.ENETUNREACH) {
		panic("unexpected peer route")
	}
}

func (s *service) verify(address netip.Addr, label string) {
	s.address = address
	s.server = &http.Server{
		ReadTimeout: time.Second, WriteTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if s.mode == probe.RoundTrip && r.Method == "POST" && r.Host == "api" && strings.HasPrefix(r.RequestURI, "/stream/") {
				serveChunks(w, r)
				return
			}
			if s.pause != nil && s.pause.upload && r.Method == "POST" && r.Host == "api" && r.RequestURI == "/upload" {
				s.pause.receiveUpload(r)
				return
			}
			if r.Method != "GET" || r.Host != "api" {
				http.NotFound(w, r)
				return
			}
			if s.pause != nil && !s.pause.upload && r.RequestURI == "/partial" {
				s.pause.serve(w, r)
				return
			}
			if r.RequestURI == "/ready" {
				io.WriteString(w, label)
				return
			}
			if token, ok := strings.CutPrefix(r.RequestURI, "/peer/"); ok && s.peer != nil && len(token) == 32 {
				select {
				case peer := <-s.peer:
					body, err := peer.Exchange(r.Context(), token)
					if err != nil {
						http.Error(w, "peer failed", http.StatusBadGateway)
						return
					}
					s.peer <- peer
					w.Write(body)
				default:
					http.Error(w, "peer unavailable", http.StatusServiceUnavailable)
				}
				return
			}
			if path, ok := strings.CutPrefix(r.RequestURI, "/job/"); ok && s.job != nil {
				slot, token, ok := strings.Cut(path, "/")
				if !ok || (slot != "1" && slot != "2") || len(token) != 32 {
					http.NotFound(w, r)
					return
				}
				select {
				case job := <-s.job[slot[0]-'1']:
					body, err := job.Exchange(r.Context(), token)
					if err != nil {
						http.Error(w, "job failed", http.StatusBadGateway)
						return
					}
					if s.restored && slot == "2" {
						// Only one handler can own these pipes at a time.
						s.job[1] <- job
					}
					w.Write(body)
				default:
					http.Error(w, "job unavailable", http.StatusServiceUnavailable)
				}
				return
			}
			if probe, ok := strings.CutPrefix(r.RequestURI, "/probe/"); ok && len(probe) == 32 {
				io.WriteString(w, label+":"+probe)
				return
			}
			http.NotFound(w, r)
		}),
	}
	if s.restored || probe.Series(s.mode) {
		// The gap between requests may exceed the active I/O deadline.
		s.server.IdleTimeout = seriesIdle
	}
	s.done = make(chan error, 1)
	go func() { s.done <- s.server.Serve(s.listener) }()
	file := os.NewFile(uintptr(s.client), "direct")
	// This supervisor-only probe runs before any relay route is bound.
	c, err := dialService(file, netip.AddrPortFrom(s.address, servicePort))
	check(err)
	body, err := s.fetch(context.Background(), c, "/ready")
	check(file.Close())
	check(err)
	if string(body) != label {
		panic("incorrect service response")
	}
	if len(s.extra) == 0 {
		check(s.close())
	}
}

func (s *service) close() error {
	if err := s.server.Close(); err != nil {
		return err
	}
	if err := <-s.done; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *service) connect(route relay.Route, file *os.File) (net.Conn, error) {
	target := netip.AddrPortFrom(s.address, servicePort)
	if !s.destination.Allows(route, "api", "tcp4", target) {
		return nil, errDestination
	}
	return dialService(file, target)
}

func dialService(file *os.File, target netip.AddrPort) (net.Conn, error) {
	if err := syscall.Connect(int(file.Fd()), &syscall.SockaddrInet4{Addr: target.Addr().As4(), Port: int(target.Port())}); err != nil {
		return nil, err
	}
	c, err := net.FileConn(file)
	if err != nil {
		return nil, err
	}
	if err := c.SetDeadline(time.Now().Add(time.Second)); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (s *service) get(ctx context.Context, route relay.Route, file *os.File, path string) ([]byte, error) {
	c, err := s.connect(route, file)
	if err != nil {
		return nil, err
	}
	return s.fetch(ctx, c, path)
}

func (s *service) fetch(ctx context.Context, c net.Conn, path string) ([]byte, error) {
	defer c.Close()
	return s.fetchRequest(ctx, c, bufio.NewReader(c), path, true)
}

func (s *service) fetchRequest(ctx context.Context, c net.Conn, reader *bufio.Reader, path string, last bool) ([]byte, error) {
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if path == "/partial" && s.pause.upload {
		return nil, s.pause.sendUpload(ctx, c)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://api"+path, nil)
	if err != nil {
		return nil, err
	}
	request.Close = last
	if err := request.Write(c); err != nil {
		return nil, err
	}
	response, err := http.ReadResponse(reader, request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("service refused request")
	}
	if path == "/partial" {
		return nil, s.pause.readPrefix(ctx, response.Body, nil)
	}
	return io.ReadAll(io.LimitReader(response.Body, relay.Limit+1))
}

// The first GET on a restored checkout uses a separate socket and
// commits once. All subsequent turns can reach only the read pipe.
func (s *service) readSeries(ctx context.Context, link *relay.Link, route relay.Route, fd int) (err error) {
	client := s.newSeriesClient(route, fd)
	defer func() { err = errors.Join(err, client.close()) }()
	turns := relay.SeriesLimit
	if s.warm && !s.session {
		// Only the demand GET and one warm GET on this launch.
		turns = 2
	}
	for i := range turns {
		started := false
		err := link.Respond(ctx, 2, func(ctx context.Context, token []byte) ([]byte, error) {
			started = true
			if len(token) != 32 {
				return nil, relay.ErrProtocol
			}
			if _, err := hex.DecodeString(string(token)); err != nil {
				return nil, relay.ErrProtocol
			}
			return client.get(ctx, "/job/2/"+string(token), i == turns-1)
		})
		if err != nil {
			// Shutdown closes the control link before cancelling ctx.
			// Idle or stop may leave a warm turn unused. Never
			// ignore a handler error or a peer cancelling a live turn.
			if s.warm && i >= 1 && !started && (errors.Is(err, io.ErrClosedPipe) ||
				(ctx.Err() != nil && errors.Is(err, context.Canceled))) {
				return nil
			}
			return err
		}
	}
	if s.warm {
		// The client can wait long enough to require a fresh socket.
		return nil
	}
	want := seriesSpares
	if !s.readWake {
		want-- // Only the restore boot includes the idle gap.
	}
	if len(client.unused) != want {
		return errors.New("unexpected checkout socket count")
	}
	return nil
}

// Use only sockets created inside the verified service namespace.
func (s *service) respond(ctx context.Context, link *relay.Link, route relay.Route) error {
	results := make(chan error, 2)
	for i, fd := range s.extra {
		if s.readWake && i == 0 {
			// No responder or dial for the write slot on wake.
			results <- syscall.Close(fd)
			continue
		}
		go func() {
			if s.restored && i == 1 {
				results <- s.readSeries(ctx, link, route, fd)
				return
			}
			file := os.NewFile(uintptr(fd), "guest-client")
			if s.mode == probe.RoundTrip || ((s.mode == probe.ClientClose || s.mode == probe.UploadClose) && i == 0) {
				err := s.transfer(ctx, link, byte(i+1), route, file)
				if s.mode == probe.ClientClose || s.mode == probe.UploadClose {
					err = s.pause.check(err, file.Close())
				} else {
					err = errors.Join(err, file.Close())
				}
				results <- err
				return
			}
			err := link.Respond(ctx, byte(i+1), func(ctx context.Context, token []byte) ([]byte, error) {
				if len(token) != 32 {
					return nil, relay.ErrProtocol
				}
				if _, err := hex.DecodeString(string(token)); err != nil {
					return nil, relay.ErrProtocol
				}
				if s.pause != nil {
					if i == 0 {
						return s.get(ctx, route, file, "/partial")
					}
					wait := s.pause.read
					if s.mode == probe.ClientClose || s.mode == probe.UploadClose {
						wait = s.pause.closed
					}
					select {
					case <-wait:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				if s.mode == probe.Normal {
					path := [2]string{"/job/1/", "/job/2/"}
					return s.get(ctx, route, file, path[i]+string(token))
				}
				return s.get(ctx, route, file, "/probe/"+string(token))
			})
			if s.pause != nil && i == 0 {
				err = s.pause.check(err, file.Close())
			} else {
				err = errors.Join(err, file.Close())
			}
			results <- err
		}()
	}
	return errors.Join(<-results, <-results, s.close())
}

// The shared test keeps one HTTP client per namespace. Close the first
// listener before returning its reply so the peer must work without it.
func (s *service) respondProjects(ctx context.Context, link *relay.Projects, first, second relay.Route) error {
	projects := []struct {
		app   *service
		route relay.Route
	}{{s.first, first}, {s, second}}
	if probe.Series(s.mode) {
		if err := errors.Join(s.retireSeries(ctx, link, second), s.close()); err != nil {
			return err
		}
		projects = projects[:1]
	} else if s.mode == probe.StopProject {
		// The peer can answer only after the primary service has
		// observed cancellation and closed its listener.
		file := os.NewFile(uintptr(s.extra[0]), "primary-client")
		err := link.ServeExchange(ctx, second, func(ctx context.Context, token []byte, stream *relay.Stream) error {
			return s.exchange(ctx, second, file, token, stream)
		})
		if err = errors.Join(s.pause.check(err, file.Close()), s.close()); err != nil {
			return err
		}
		projects = projects[:1]
	}
	for _, project := range projects {
		app := project.app
		file := os.NewFile(uintptr(app.extra[0]), "project-client")
		// Try the other project's route on the same socket first. Only
		// the policy error is acceptable, and the authorized dial below
		// must still be able to use the untouched socket.
		other := second
		if project.route == second {
			other = first
		}
		if c, err := app.connect(other, file); err != errDestination {
			if c != nil {
				c.Close()
			}
			file.Close()
			return errors.New("expected cross-project destination denial")
		}
		err := link.Respond(ctx, project.route, func(ctx context.Context, token []byte) ([]byte, error) {
			if len(token) != 32 {
				return nil, relay.ErrProtocol
			}
			if _, err := hex.DecodeString(string(token)); err != nil {
				return nil, relay.ErrProtocol
			}
			path := "/probe/"
			if project.route == second {
				// Cancel the unused slot before dispatch. Neither its EOF nor
				// a retry on the retired pipes may affect the other exchange.
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				select {
				case p := <-app.job[0]:
					if _, err := p.Exchange(canceled, string(token)); err != context.Canceled {
						return nil, errors.New("slot cancellation failed")
					}
					if _, err := p.Exchange(ctx, string(token)); err != os.ErrClosed {
						return nil, errors.New("retired slot reused")
					}
				default:
					return nil, errors.New("missing first slot")
				}
				path = "/job/2/"
			}
			body, err := app.get(ctx, project.route, file, path+string(token))
			return body, errors.Join(err, app.close())
		})
		if err = errors.Join(err, file.Close()); err != nil {
			return err
		}
	}
	return nil
}

// Use the API job's two private pipes in order on the same route.
// In the active case the supervisor holds the third reply itself.
func (s *service) retireSeries(ctx context.Context, link *relay.Projects, route relay.Route) (err error) {
	client := s.newSeriesClient(route, s.extra[0])
	defer func() { err = errors.Join(err, client.close()) }()
	for _, path := range []string{"/job/1/", "/job/2/"} {
		err := link.Respond(ctx, route, func(ctx context.Context, token []byte) ([]byte, error) {
			if len(token) != 32 {
				return nil, relay.ErrProtocol
			}
			if _, err := hex.DecodeString(string(token)); err != nil {
				return nil, relay.ErrProtocol
			}
			body, err := client.get(ctx, path+string(token), false)
			if err == nil && path == "/job/2/" && s.pause != nil {
				s.pause.awaitPrefix.Store(true)
			}
			return body, err
		})
		if err != nil {
			return err
		}
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err = link.Respond(wait, route, func(ctx context.Context, token []byte) ([]byte, error) {
		if s.pause == nil || len(token) != 32 {
			return nil, relay.ErrProtocol
		}
		if _, err := hex.DecodeString(string(token)); err != nil {
			return nil, relay.ErrProtocol
		}
		return client.get(ctx, "/partial", true)
	})
	if wait.Err() == nil {
		if s.pause != nil && err == errInterrupted {
			// readPrefix requires a closed connection from the cancel hook.
			client.conn = nil
			if len(client.unused) != seriesSpares {
				return errors.New("active series did not reuse the socket")
			}
			return s.pause.check(err, nil)
		}
		if s.pause == nil && err == context.Canceled {
			if len(client.unused) != seriesSpares-1 {
				return errors.New("expected one shared service socket replacement")
			}
			return nil
		}
	}
	return errors.Join(errors.New("missing series cancellation"), err, wait.Err())
}
