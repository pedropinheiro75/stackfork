package dockerapi

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

func TestAttachRefusal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := serveJob(t, t.Context(), unexpectedRun(t))
		p.create()
		for name, change := range map[string]func(*http.Request){
			"no upgrade":     func(*http.Request) {},
			"other protocol": func(r *http.Request) { r.Header.Set("Connection", "Upgrade"); r.Header.Set("Upgrade", "h2c") },
			"no connection":  func(r *http.Request) { r.Header.Set("Upgrade", "tcp") },
		} {
			r := p.request(p.path("attach"), nil)
			change(r)
			resp, err := p.client.Do(r)
			if err != nil {
				t.Fatal(name, err)
			}
			resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Error(name, resp.Status)
			}
		}
		p.attach().Close()
	})
}

func TestAttachInput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := serveJob(t, t.Context(), unexpectedRun(t))
		p.create()
		conn, err := p.listener.dial()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: docker\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: 0\r\n\r\ninput", p.path("attach")); err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, conn); got != "" {
			t.Fatalf("%q", got)
		}
		p.finished(errInput)
	})
}

// Cancellation closes the connection, so a blocked attach reply ends at once.
func TestAttachBlockedReply(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := serveJob(t, ctx, unexpectedRun(t))
		p.create()
		begin := time.Now()
		conn := p.stall("attach", "")
		cancel()
		<-p.Done()
		if got := time.Since(begin); got != 0 {
			t.Error(got)
		}
		if got := readAll(t, conn); got != "" {
			t.Errorf("%q", got)
		}
		p.finished(context.Canceled)
	})
}

// heldHijack blocks the takeover of a connection until release closes.
type heldHijack struct {
	*httptest.ResponseRecorder
	release chan struct{}
	conn    net.Conn
	err     error
}

func (h *heldHijack) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	<-h.release
	if h.err != nil {
		return nil, nil, h.err
	}
	return h.conn, bufio.NewReadWriter(bufio.NewReader(h.conn), bufio.NewWriter(h.conn)), nil
}

// The job can end before attach knows its connection. The handler must then
// close the connection itself, and the job isn't done until it has.
func TestAttachCanceledTakeover(t *testing.T) {
	for name, failure := range map[string]error{"taken": nil, "failed": errors.New("no takeover")} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				p := serveJob(t, ctx, unexpectedRun(t))
				p.create()
				client, server := net.Pipe()
				defer client.Close()
				defer server.Close()
				w := &heldHijack{httptest.NewRecorder(), make(chan struct{}), server, failure}
				r := httptest.NewRequest("POST", p.path("attach"), nil)
				r.Header.Set("Connection", "Upgrade")
				r.Header.Set("Upgrade", "tcp")
				returned := make(chan struct{})
				go func() {
					defer close(returned)
					p.ServeHTTP(w, r)
				}()
				synctest.Wait()
				cancel()
				p.pending()
				close(w.release)
				<-p.Done()
				if failure == nil {
					if got := readAll(t, client); got != "" {
						t.Errorf("%q", got)
					}
				} else if w.Code != 500 {
					t.Error(w.Code)
				}
				<-returned
				p.finished(context.Canceled)
			})
		})
	}
}
