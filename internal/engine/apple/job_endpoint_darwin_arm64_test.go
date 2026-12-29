package apple

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
)

// newEndpoint makes a real private directory with a path that is short enough
// for a socket. The test must leave it empty or remove it.
func newEndpoint(t *testing.T) *jobEndpoint {
	t.Helper()
	dir, err := os.MkdirTemp("/private/tmp", "sf-docker-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	e, err := openJobEndpoint(dir)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *jobEndpoint) checkGone(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(e.dir); !os.IsNotExist(err) {
		t.Fatal("the endpoint directory is still there")
	}
}

func TestJobEndpointDirectory(t *testing.T) {
	e := newEndpoint(t)
	refuse := func(name, dir string) {
		t.Helper()
		if _, err := openJobEndpoint(dir); err != errJobEndpoint {
			t.Error("accepted", name, err)
		}
	}
	link := filepath.Join(physicalJobDir(t), "link")
	if err := os.Symlink(e.dir, link); err != nil {
		t.Fatal(err)
	}
	refuse("a relative path", "endpoint")
	refuse("an unclean path", e.dir+"/")
	refuse("a missing directory", e.dir+"-missing")
	refuse("a link", link)
	refuse("a shared directory", "/private/tmp")
	for _, mode := range []os.FileMode{0755, 0710, 0701, 0500} {
		if err := os.Chmod(e.dir, mode); err != nil {
			t.Fatal(err)
		}
		refuse("another mode", e.dir)
	}
	if err := os.Chmod(e.dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(e.path(), nil, 0600); err != nil {
		t.Fatal(err)
	}
	refuse("a used directory", e.dir)
	if _, err := e.listen(); err == nil {
		t.Error("replaced a file with the socket")
	}
	info, err := os.Lstat(e.path())
	if err != nil {
		t.Fatal("lost the regular file")
	}
	if e.take(idOf(info)) != errJobReplaced {
		t.Error("took a regular file for the socket")
	}
	e.files = nil
	if !errors.Is(e.remove(), errJobReplaced) {
		t.Error("removed an unknown file")
	}
	if _, err := os.Lstat(e.path()); err != nil {
		t.Error("deleted an unknown file")
	}
}

func physicalJobDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// Only the known socket and its empty directory may go away.
func TestJobEndpointRemove(t *testing.T) {
	bind := func(t *testing.T, path string) {
		t.Helper()
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		l.SetUnlinkOnClose(false)
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, e *jobEndpoint) (kept string)
	}{
		{"unchanged", func(*testing.T, *jobEndpoint) string { return "" }},
		{"socket_removed", func(t *testing.T, e *jobEndpoint) string {
			if err := os.Remove(e.path()); err != nil {
				t.Fatal(err)
			}
			return ""
		}},
		{"directory_removed", func(t *testing.T, e *jobEndpoint) string {
			if err := os.RemoveAll(e.dir); err != nil {
				t.Fatal(err)
			}
			return ""
		}},
		{"other_socket", func(t *testing.T, e *jobEndpoint) string {
			if err := os.Remove(e.path()); err != nil {
				t.Fatal(err)
			}
			bind(t, e.path())
			return e.path()
		}},
		{"other_file", func(t *testing.T, e *jobEndpoint) string {
			if err := errors.Join(os.Remove(e.path()), os.WriteFile(e.path(), []byte("kept"), 0600)); err != nil {
				t.Fatal(err)
			}
			return e.path()
		}},
		{"extra_file", func(t *testing.T, e *jobEndpoint) string {
			path := filepath.Join(e.dir, "extra")
			if err := os.WriteFile(path, []byte("kept"), 0600); err != nil {
				t.Fatal(err)
			}
			return path
		}},
		{"other_directory", func(t *testing.T, e *jobEndpoint) string {
			moved := e.dir + "-moved"
			t.Cleanup(func() { os.RemoveAll(moved) })
			if err := errors.Join(os.Rename(e.dir, moved), os.Mkdir(e.dir, 0700)); err != nil {
				t.Fatal(err)
			}
			bind(t, e.path())
			return e.path()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEndpoint(t)
			l, err := e.listen()
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Lstat(e.path())
			if err != nil || info.Mode() != os.ModeSocket|0600 {
				t.Fatal("the socket is not private")
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Lstat(e.path()); err != nil {
				t.Fatal("closing the listener removed the file")
			}
			kept := tc.change(t, e)
			err = e.remove()
			if kept == "" {
				if err != nil {
					t.Fatal("cannot remove the endpoint", err)
				}
				e.checkGone(t)
				return
			}
			if !errors.Is(err, errJobReplaced) {
				t.Fatal("did not report the replacement", err)
			}
			if _, err := os.Lstat(kept); err != nil {
				t.Fatal("removed a file of somebody else")
			}
		})
	}
}

// jobTrial serves a function that no test here may start.
type jobTrial struct {
	*jobEndpoint
	jobServer
	lines  chan string
	ctx    context.Context
	cancel context.CancelFunc
	done   chan error
}

func newJobTrial(t *testing.T) *jobTrial {
	t.Helper()
	s := &jobTrial{jobEndpoint: newEndpoint(t), lines: make(chan string, 2), done: make(chan error, 1)}
	s.ctx, s.cancel = context.WithCancel(t.Context())
	t.Cleanup(s.cancel)
	s.jobServer = jobServer{
		run: func(context.Context) (dockerapi.Result, error) {
			t.Error("the job ran")
			return dockerapi.Result{}, nil
		},
		publish:   func(line string) error { s.lines <- line; return nil },
		admission: time.Minute, drain: 200 * time.Millisecond,
	}
	return s
}

func (s *jobTrial) start(t *testing.T) {
	t.Helper()
	go func() { s.done <- s.serve(s.ctx, s.jobEndpoint) }()
	select {
	case line := <-s.lines:
		if line != "unix://"+s.path()+"\n" {
			t.Fatal("unexpected publication")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no publication")
	}
}

func (s *jobTrial) ended(t *testing.T, want error) {
	t.Helper()
	select {
	case err := <-s.done:
		if !errors.Is(err, want) {
			t.Fatal("the endpoint ended for another reason") // It can have a private path.
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the endpoint did not close")
	}
	if len(s.lines) != 0 {
		t.Error("published more than one line")
	}
	if _, err := net.Dial("unix", s.path()); err == nil {
		t.Error("the socket still accepts clients")
	}
	if err := s.remove(); err != nil {
		t.Fatal(err)
	}
	s.checkGone(t)
}

func (s *jobTrial) dial(t *testing.T) net.Conn {
	t.Helper()
	conn, err := net.Dial("unix", s.path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return conn
}

func TestJobEndpointServe(t *testing.T) {
	t.Run("canceled", func(t *testing.T) {
		s := newJobTrial(t)
		s.start(t)
		s.cancel()
		s.ended(t, context.Canceled)
	})
	t.Run("canceled_before", func(t *testing.T) {
		s := newJobTrial(t)
		s.cancel()
		s.start(t)
		s.ended(t, context.Canceled)
	})
	t.Run("unused", func(t *testing.T) {
		s := newJobTrial(t)
		s.admission = 50 * time.Millisecond
		s.start(t)
		s.ended(t, dockerapi.ErrWithdrawn)
	})
	t.Run("unpublished", func(t *testing.T) {
		s := newJobTrial(t)
		failure := errors.New("no reader")
		s.publish = func(string) error { return failure }
		go func() { s.done <- s.serve(s.ctx, s.jobEndpoint) }()
		s.ended(t, failure)
	})
	t.Run("busy_name", func(t *testing.T) {
		s := newJobTrial(t)
		if err := os.WriteFile(s.path(), []byte("kept"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := s.serve(s.ctx, s.jobEndpoint); err == nil || len(s.lines) != 0 {
			t.Fatal("served without its own socket", err)
		}
		if data, err := os.ReadFile(s.path()); err != nil || string(data) != "kept" || s.remove() == nil {
			t.Fatal("changed the other file")
		}
	})
	// The socket is already bound during the handoff, but nobody answers yet.
	t.Run("early_client", func(t *testing.T) {
		s := newJobTrial(t)
		admit := make(chan struct{})
		s.publish = func(line string) error { s.lines <- line; <-admit; return nil }
		s.start(t)
		conn := s.dial(t)
		if _, err := io.WriteString(conn, "GET /_ping HTTP/1.1\r\nHost: docker\r\n\r\n"); err != nil {
			t.Fatal("cannot send a request")
		}
		if err := conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
			t.Fatal("cannot limit the read")
		}
		in := bufio.NewReader(conn)
		if _, err := in.Peek(1); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Error("answered a client before the handoff")
		}
		close(admit)
		if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			t.Fatal("cannot limit the read")
		}
		if resp, err := http.ReadResponse(in, nil); err != nil || resp.StatusCode != http.StatusOK {
			t.Error("lost the early client")
		}
		s.cancel()
		s.ended(t, context.Canceled)
	})
	t.Run("refused_client", func(t *testing.T) {
		s := newJobTrial(t)
		failure := errors.New("no handoff")
		refuse := make(chan struct{})
		s.publish = func(line string) error { s.lines <- line; <-refuse; return failure }
		s.start(t)
		conn := s.dial(t)
		io.WriteString(conn, "GET /_ping HTTP/1.1\r\nHost: docker\r\n\r\n")
		close(refuse)
		if n, err := conn.Read(make([]byte, 1)); n != 0 || !closedByPeer(err) {
			t.Error("answered a client after a failed handoff")
		}
		s.ended(t, failure)
	})
	t.Run("other_requests", func(t *testing.T) {
		s := newJobTrial(t)
		s.start(t)
		client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
			DialContext: func(context.Context, string, string) (net.Conn, error) { return net.Dial("unix", s.path()) },
		}}
		defer client.CloseIdleConnections()
		for path, want := range map[string]int{
			"/_ping": 200, "/v1.51/containers/json": 501, "/v1.51/images/create?fromImage=x": 400, "/v1.50/version": 400,
		} {
			resp, err := client.Get("http://docker" + path)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != want {
				t.Error(path, resp.StatusCode)
			}
		}
		// The job is refused, but stays available.
		resp, err := client.Post("http://docker/v1.51/containers/create", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Error(resp.StatusCode)
		}
		select {
		case <-s.done:
			t.Fatal("a refused request ended the endpoint")
		default:
		}
		s.cancel()
		s.ended(t, context.Canceled)
	})
	t.Run("silent_clients", func(t *testing.T) {
		s := newJobTrial(t)
		s.start(t)
		// Every slot goes to a client that sends nothing or half a request.
		var silent net.Conn
		for i := range jobConnections {
			conn := s.dial(t)
			if silent = conn; i%2 == 0 {
				if _, err := io.WriteString(conn, "GET /_ping HTTP/1.1\r\nHost:"); err != nil {
					t.Fatal(err)
				}
			}
		}
		// The server closes the next one at once, long before its limit for
		// the headers.
		extra := s.dial(t)
		if err := extra.SetDeadline(time.Now().Add(jobIdle / 2)); err != nil {
			t.Fatal(err)
		}
		if n, err := extra.Read(make([]byte, 1)); n != 0 || !closedByPeer(err) {
			t.Fatal("served more clients than the limit", n, err)
		}
		// A silent client is still connected, and the server would keep it for
		// almost all of jobIdle. Only the shorter drain can end it sooner.
		if err := silent.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		if _, err := silent.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatal("the silent client was not connected", err)
		}
		began := time.Now()
		s.cancel()
		s.ended(t, context.Canceled)
		if took := time.Since(began); took > jobIdle/2 {
			t.Error("silent clients held the endpoint past its drain for", took)
		}
	})
	t.Run("long_header", func(t *testing.T) {
		s := newJobTrial(t)
		s.start(t)
		conn := s.dial(t)
		// The server can stop reading before the end of the write.
		io.WriteString(conn, "GET /_ping HTTP/1.1\r\nHost: docker\r\nX-Long: "+strings.Repeat("x", 64<<10)+"\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err == nil && resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
			t.Error("accepted a long header", resp.StatusCode)
		}
		s.cancel()
		s.ended(t, context.Canceled)
	})
}

func closedByPeer(err error) bool {
	var limit net.Error
	return err != nil && !(errors.As(err, &limit) && limit.Timeout())
}
