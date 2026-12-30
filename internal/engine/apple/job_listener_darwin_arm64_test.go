package apple

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

type accepted struct {
	conn net.Conn
	err  error
}

// slotTrial is a listener with one slot on a real private endpoint.
type slotTrial struct {
	*jobListener
	endpoint *jobEndpoint
	deadline time.Time // For every operation on a socket.
}

func newSlotTrial(t *testing.T) *slotTrial {
	t.Helper()
	s := &slotTrial{endpoint: newEndpoint(t), deadline: time.Now().Add(10 * time.Second)}
	socket, err := s.endpoint.listen()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { socket.Close() })
	if err := socket.SetDeadline(s.deadline); err != nil {
		t.Fatal(err)
	}
	s.jobListener = &jobListener{Listener: socket, slots: make(chan struct{}, 1)}
	return s
}

func (s *slotTrial) dial(t *testing.T) *net.UnixConn {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: s.endpoint.path(), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(s.deadline); err != nil {
		t.Fatal(err)
	}
	return conn
}

// accept waits in the background for the next connection that gets a slot.
func (s *slotTrial) accept() <-chan accepted {
	next := make(chan accepted, 1)
	go func() {
		conn, err := s.Accept()
		next <- accepted{conn, err}
	}()
	return next
}

func (s *slotTrial) take(t *testing.T, next <-chan accepted) net.Conn {
	t.Helper()
	a := <-next // The deadline of the socket bounds it.
	if a.err != nil {
		t.Fatal(a.err)
	}
	t.Cleanup(func() { a.conn.Close() })
	if err := a.conn.SetDeadline(s.deadline); err != nil {
		t.Fatal(err)
	}
	return a.conn
}

// full needs a pending accept. The listener closes a client only when it has
// no free slot, so the end of the stream proves the refusal.
func (s *slotTrial) full(t *testing.T, when string) {
	t.Helper()
	if n, err := s.dial(t).Read(make([]byte, 1)); n != 0 || !closedByPeer(err) {
		t.Fatal("a client got the slot", when, n, err)
	}
}

// The peer learns that the output is complete, and can still answer. Until the
// full close the connection counts against the limit.
func TestJobListenerHalfClose(t *testing.T) {
	s := newSlotTrial(t)
	next := s.accept()
	client := s.dial(t)
	server := s.take(t, next)
	stream, ok := server.(interface{ CloseWrite() error })
	if !ok {
		t.Fatal("an accepted connection cannot close only its write side")
	}

	// More than the socket can buffer, so the client must read during the write.
	output := bytes.Repeat([]byte("output\x00\xff\n"), 128<<10)
	sent := make(chan error, 1)
	go func() {
		_, err := server.Write(output)
		sent <- errors.Join(err, stream.CloseWrite())
	}()
	got, err := io.ReadAll(client)
	if err != nil || !bytes.Equal(got, output) {
		t.Fatal("the client did not get the complete output and its end", len(got), err)
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}

	next = s.accept()
	s.full(t, "after the half-close")
	if _, err := client.Write([]byte("received")); err != nil {
		t.Fatal(err)
	}
	if err := client.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if reply, err := io.ReadAll(server); err != nil || string(reply) != "received" {
		t.Fatalf("lost the reply after the half-close: %q %v", reply, err)
	}
	s.full(t, "after the end of both directions")

	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	s.dial(t)
	second := s.take(t, next)

	// The first connection has no slot left to give back.
	if err := server.Close(); !errors.Is(err, net.ErrClosed) {
		t.Error("lost the error of a repeated close", err)
	}
	if err := stream.CloseWrite(); !errors.Is(err, net.ErrClosed) {
		t.Error("lost the error of a half-close after the close", err)
	}
	next = s.accept()
	s.full(t, "of another connection")
	if s.join(20 * time.Millisecond) {
		t.Fatal("joined before the last connection closed")
	}
	if err := s.Listener.Close(); err != nil {
		t.Fatal(err)
	}
	if a := <-next; !errors.Is(a.err, net.ErrClosed) {
		t.Fatal("accepted a client after the close", a.err)
	}

	joined := make(chan bool, 1)
	go func() { joined <- s.join(10 * time.Second) }()
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if !<-joined {
		t.Error("the closed connections did not drain")
	}
}

func TestJobListenerHalfCloseUnsupported(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	conn := net.Conn(&jobConn{Conn: a, release: func() {}})
	defer conn.Close()
	stream, ok := conn.(interface{ CloseWrite() error })
	if !ok {
		t.Fatal("an accepted connection cannot close only its write side")
	}
	if err := stream.CloseWrite(); !errors.Is(err, errors.ErrUnsupported) {
		t.Error("reported a half-close that did not happen", err)
	}
}
