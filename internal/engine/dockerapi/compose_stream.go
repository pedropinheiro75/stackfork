package dockerapi

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"
)

// printLimit bounds the delivery of all output. Compose reads it line by line,
// and can take more than 5 seconds for 1 MiB of short lines.
const printLimit = 30 * time.Second

// attach keeps reading, because Compose closes its side only after it has read
// the output to its end. An earlier end means that nobody reads the output.
// Another peer can close its side without reading. The end of its input, seen
// after the socket took all output, proves only that it closed.
func (c *ComposeJob) attach(w http.ResponseWriter, r *http.Request) {
	if !only(r, "Upgrade", "tcp") || !only(r, "Connection", "Upgrade") {
		reject(w, http.StatusBadRequest, "unsupported attach request")
		return
	}
	c.job.open(w, r, func(conn net.Conn) {
		n, err := conn.Read(make([]byte, 1))
		c.mu.Lock()
		ended := c.ended
		c.mu.Unlock()
		switch {
		case n != 0:
			c.job.cancel(errInput)
		case err == io.EOF && ended:
			close(c.printed)
		default:
			c.job.cancel(errClient)
		}
	})
}

// deliver sends the output and waits until the client closes its side.
// Compose drops the output that it hasn't read when it learns about the exit,
// and still exits 0.
func (c *ComposeJob) deliver(result Result) error {
	limit := time.NewTimer(printLimit)
	defer limit.Stop()
	if err := c.job.write(result, printLimit); err != nil {
		return c.fail(err)
	}
	stream, ok := c.job.stream.(interface{ CloseWrite() error })
	if !ok {
		return c.fail(errHalf)
	}
	c.mu.Lock()
	c.ended = true
	c.mu.Unlock()
	if err := stream.CloseWrite(); err != nil {
		return c.fail(err)
	}
	select {
	case <-c.printed:
	case <-c.job.ctx.Done():
	case <-limit.C:
		return c.fail(errPrinted)
	}
	return context.Cause(c.job.ctx)
}

// fail ends the job with a delivery error and returns the first reason. When
// the job ends for another reason, it closes the stream, so a delivery in
// progress breaks as a result of that.
func (c *ComposeJob) fail(err error) error {
	c.job.cancel(err)
	return context.Cause(c.job.ctx)
}

// start runs the job only if the client can also learn how it ended. Compose
// sends start and events at the same time, in any order, so the reply waits
// for the event stream. The setup limit bounds that wait.
func (c *ComposeJob) start(w http.ResponseWriter, r *http.Request) {
	if !plain(w, r) {
		return
	}
	if stage := c.stage(); stage != jobAttached && stage != jobWaiting {
		conflict(w)
		return
	}
	if !patient(w) {
		return
	}
	select {
	case <-c.job.waiting:
	case <-c.job.ctx.Done():
	case <-r.Context().Done():
	}
	// The client can close only its side and still read the reply. Without an
	// error here, the server would answer 200. The job stays available.
	if r.Context().Err() != nil {
		reject(w, http.StatusBadRequest, "start request ended early")
		return
	}
	c.job.start(w, r)
}

// patient replaces the server's deadlines for a reply that has to wait. A read
// timeout would look like a lost client.
func patient(w http.ResponseWriter) bool {
	c := http.NewResponseController(w)
	if c.SetReadDeadline(time.Time{}) != nil || c.SetWriteDeadline(time.Now().Add(setupLimit+socketLimit)) != nil {
		reject(w, http.StatusInternalServerError, "job request failed")
		return false
	}
	return true
}

// events owns the run. The client keeps this connection open until the
// container ends, so its loss cancels the function.
func (c *ComposeJob) events(w http.ResponseWriter, r *http.Request) {
	if !plain(w, r) {
		return
	}
	if !c.job.claim(jobAttached) {
		conflict(w)
		return
	}
	c.job.serve(w, r, c.deliver, func(result Result, err error) error {
		return c.exit(w, r, result, err)
	})
}

type event struct {
	Type, Action string
	Actor        struct {
		ID         string
		Attributes map[string]string
	}
	Time     int64 `json:"time"`
	TimeNano int64 `json:"timeNano"`
}

// exit tells the client that the container ended, and waits until the socket
// takes a reply with the final state. Without that receipt a lost client would
// look like a success.
func (c *ComposeJob) exit(w http.ResponseWriter, r *http.Request, result Result, err error) error {
	end := &final{code: result.ExitCode}
	if err != nil {
		end = &final{code: 125, failure: "job failed"}
	}
	if err == errStopped {
		end.failure = "job was stopped"
	}
	c.mu.Lock()
	c.final = end
	c.mu.Unlock()
	now := time.Now()
	e := event{Type: "container", Action: "die", Time: now.Unix(), TimeNano: now.UnixNano()}
	e.Actor.ID = c.job.id
	e.Actor.Attributes = c.labels()
	e.Actor.Attributes["name"] = c.name()
	e.Actor.Attributes["exitCode"] = strconv.Itoa(int(end.code))
	json.NewEncoder(w).Encode(e)
	if err := flush(w); err != nil {
		return err
	}
	limit := time.NewTimer(socketLimit)
	defer limit.Stop()
	select {
	case <-c.receipt:
		return nil
	case <-limit.C:
	case <-r.Context().Done():
	}
	// The client can close this stream right after it asks for the state.
	select {
	case <-c.receipt:
		return nil
	default:
		return errReceipt
	}
}

// stop answers Ctrl-C. In a terminal, the client keeps the event stream open.
// Otherwise it closes the stream just before, which cancels the job already.
// Success says that the container stopped, so only Done allows it. A client that
// closes its side early gets an error, because it can still read the reply.
func (c *ComposeJob) stop(w http.ResponseWriter, r *http.Request) {
	if !plain(w, r) {
		return
	}
	if c.stage() == jobIdle {
		conflict(w)
		return
	}
	if !patient(w) {
		return
	}
	c.job.cancel(errStopped)
	limit := time.NewTimer(socketLimit)
	defer limit.Stop()
	select {
	case <-c.Done():
	case <-limit.C:
	case <-r.Context().Done():
	}
	select {
	case <-c.Done():
		w.WriteHeader(http.StatusNoContent)
	default:
		reject(w, http.StatusInternalServerError, "job is still stopping")
	}
}
