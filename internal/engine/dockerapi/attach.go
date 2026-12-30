package dockerapi

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"time"
)

const attachReply = "HTTP/1.1 101 UPGRADED\r\n" +
	"Content-Type: application/vnd.docker.multiplexed-stream\r\n" +
	"Connection: Upgrade\r\nUpgrade: tcp\r\n\r\n"

// attach never reads from the connection again: docker run half-closes its
// side right after the upgrade, so end of input says nothing about whether
// the client is still there.
func (j *Job) attach(w http.ResponseWriter, r *http.Request) {
	j.open(w, r, func(net.Conn) {})
}

// open takes over the connection for the job's output. It calls hold after
// the reply is sent, and counts as work until hold returns.
func (j *Job) open(w http.ResponseWriter, r *http.Request, hold func(net.Conn)) {
	if !bodyless(r) || r.Header.Get("Upgrade") != "tcp" || r.Header.Get("Connection") != "Upgrade" {
		reject(w, http.StatusBadRequest, "unsupported attach request")
		return
	}
	if !j.claim(jobCreated) {
		conflict(w)
		return
	}
	defer j.work.Done()
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		reject(w, http.StatusInternalServerError, "attach failed")
		j.cancel(err)
		return
	}
	j.mu.Lock()
	j.stream = conn
	j.mu.Unlock()
	// The job can end during the takeover, before it knows the connection.
	if !j.claim(jobAttaching) {
		conn.Close()
		return
	}
	if buffered.Reader.Buffered() != 0 {
		j.cancel(errInput)
		return
	}
	if err := conn.SetWriteDeadline(time.Now().Add(socketLimit)); err != nil {
		j.cancel(err)
		return
	}
	if _, err := io.WriteString(conn, attachReply); err != nil {
		j.cancel(err)
		return
	}
	close(j.attached)
	hold(conn)
}

// deliver sends each stream as one frame and closes the connection. After
// an error, the client may have partial output and the caller must close it.
func (j *Job) deliver(result Result) error {
	if err := j.write(result, socketLimit); err != nil {
		return err
	}
	if err := j.stream.Close(); err != nil {
		return err
	}
	return context.Cause(j.ctx)
}

func (j *Job) write(result Result, limit time.Duration) error {
	if err := j.stream.SetWriteDeadline(time.Now().Add(limit)); err != nil {
		return err
	}
	for i, data := range [][]byte{result.Stdout, result.Stderr} {
		if len(data) == 0 {
			continue
		}
		header := make([]byte, 8)
		header[0] = byte(i + 1)
		binary.BigEndian.PutUint32(header[4:], uint32(len(data)))
		frame := net.Buffers{header, data}
		if _, err := frame.WriteTo(j.stream); err != nil {
			return err
		}
	}
	return nil
}
