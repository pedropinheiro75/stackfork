package dockerapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var sampleProject = ComposeProject{Name: "sf-sample", Directory: "/private/tmp/sf-sample", Image: "sha256:" + strings.Repeat("a", 64)}

// duplex is an in-memory connection that can close in one direction, like a
// Unix socket. It reads from one pipe and writes to another.
type duplex struct {
	net.Conn
	out net.Conn
}

func newDuplex() (client, server duplex) {
	clientIn, serverOut := net.Pipe()
	serverIn, clientOut := net.Pipe()
	return duplex{clientIn, clientOut}, duplex{serverIn, serverOut}
}

func (d duplex) Write(b []byte) (int, error)        { return d.out.Write(b) }
func (d duplex) CloseWrite() error                  { return d.out.Close() }
func (d duplex) SetWriteDeadline(t time.Time) error { return d.out.SetWriteDeadline(t) }
func (d duplex) Close() error                       { return errors.Join(d.Conn.Close(), d.out.Close()) }
func (d duplex) SetDeadline(t time.Time) error {
	return errors.Join(d.Conn.SetDeadline(t), d.out.SetDeadline(t))
}

type composePeer struct {
	*ComposeJob
	t        *testing.T
	listener *pipeListener
	client   *http.Client
}

func newCompose(t *testing.T, ctx context.Context, project ComposeProject, run func(context.Context) (Result, error)) *ComposeJob {
	t.Helper()
	job, err := NewComposeJob(ctx, project, run)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

// serveCompose needs a synctest bubble, like serveJob. Its cleanup proves that
// the job settles, whatever stage the test left it in.
func serveCompose(t *testing.T, ctx context.Context, run func(context.Context) (Result, error)) *composePeer {
	t.Helper()
	return serveComposeJob(t, newCompose(t, ctx, sampleProject, run))
}

func serveComposeJob(t *testing.T, job *ComposeJob) *composePeer {
	t.Helper()
	l := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	// These timeouts are shorter than a job. It must set its own.
	server := &http.Server{Handler: job, ReadTimeout: time.Second, WriteTimeout: time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	var serving sync.WaitGroup
	server.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			serving.Add(1)
		case http.StateClosed, http.StateHijacked:
			serving.Done()
		}
	}
	serving.Go(func() { server.Serve(l) })
	p := &composePeer{ComposeJob: job, t: t, listener: l}
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return p.dial() }}
	p.client = &http.Client{Transport: transport}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		server.Close()
		<-job.Done()
		serving.Wait()
	})
	return p
}

func (p *composePeer) dial() (net.Conn, error) {
	client, server := newDuplex()
	select {
	case p.listener.conns <- server:
		return client, nil
	case <-p.listener.closed:
		return nil, net.ErrClosed
	}
}

// target returns the method and path of a step, as Compose 5.5.0 sends them.
func (p *composePeer) target(step string) (method, path string) {
	project, id := p.project.Name, p.job.id
	list := prefix + `/containers/json?all=1&filters=%7B%22label%22%3A%7B`
	switch step {
	case "ping":
		return "GET", "/_ping"
	case "image":
		return "GET", prefix + "/images/hello-world/json?manifests=1"
	case "info":
		return "GET", prefix + "/info"
	case "networks", "volumes":
		return "GET", prefix + "/" + step + `?filters=%7B%22label%22%3A%7B%22com.docker.compose.project%3D` + project + `%22%3Atrue%7D%7D`
	case "list":
		return "GET", list + `%22com.docker.compose.config-hash%22%3Atrue%2C%22com.docker.compose.project%3D` + project + `%22%3Atrue%7D%7D`
	case "list service":
		return "GET", list + `%22com.docker.compose.config-hash%22%3Atrue%2C%22com.docker.compose.oneoff%3DFalse%22%3Atrue%2C%22com.docker.compose.project%3D` +
			project + `%22%3Atrue%2C%22com.docker.compose.service%3Dhello%22%3Atrue%7D%7D`
	case "list start":
		return "GET", list + `%22com.docker.compose.oneoff%3DFalse%22%3Atrue%2C%22com.docker.compose.project%3D` + project + `%22%3Atrue%7D%7D`
	case "list monitor":
		return "GET", list + `%22com.docker.compose.config-hash%22%3Atrue%2C%22com.docker.compose.oneoff%3DFalse%22%3Atrue%2C%22com.docker.compose.project%3D` + project + `%22%3Atrue%7D%7D`
	case "events":
		return "GET", prefix + `/events?filters=%7B%22label%22%3A%7B%22com.docker.compose.oneoff%3DFalse%22%3Atrue%2C%22com.docker.compose.project%3D` +
			project + `%22%3Atrue%7D%2C%22type%22%3A%7B%22container%22%3Atrue%7D%7D`
	case "inspect":
		return "GET", prefix + "/containers/" + id + "/json"
	case "create":
		return "POST", prefix + "/containers/create?name=" + project + "-hello-1"
	case "attach":
		return "POST", prefix + "/containers/" + id + "/attach?stderr=1&stdout=1&stream=1"
	case "start", "stop":
		return "POST", prefix + "/containers/" + id + "/" + step
	}
	p.t.Fatal("unknown step", step)
	return "", ""
}

var composeViews = []string{"image", "info", "networks", "volumes", "list", "list service", "list start"}

func (p *composePeer) request(method, path, body string) *http.Request {
	p.t.Helper()
	r, err := http.NewRequestWithContext(p.t.Context(), method, "http://docker"+path, strings.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	return r
}

func (p *composePeer) send(step string) (*http.Response, error) {
	method, path := p.target(step)
	body := ""
	if step == "create" {
		body = p.body
	}
	r := p.request(method, path, body)
	switch step {
	case "create":
		r.Header.Set("Content-Type", "application/json")
	case "attach":
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "tcp")
	}
	return p.client.Do(r)
}

func (p *composePeer) must(step string, status int) *http.Response {
	p.t.Helper()
	resp, err := p.send(step)
	if err != nil {
		p.t.Fatal(step, err)
	}
	if resp.StatusCode != status {
		p.t.Fatal(step, resp.Status)
	}
	return resp
}

func (p *composePeer) read(step string, status int) string {
	p.t.Helper()
	resp := p.must(step, status)
	defer resp.Body.Close()
	return readAll(p.t, resp.Body)
}

func (p *composePeer) refuse(steps ...string) {
	p.t.Helper()
	for _, step := range steps {
		if got := p.read(step, 409); got != `{"message":"job is not available for this request"}`+"\n" {
			p.t.Error(step, got)
		}
	}
}

func (p *composePeer) attach() io.ReadWriteCloser {
	p.t.Helper()
	return p.must("attach", 101).Body.(io.ReadWriteCloser)
}

// raw sends a request without an HTTP client. The test chooses the header
// lines and can close one direction of the connection.
func (p *composePeer) raw(step string, headers ...string) duplex {
	p.t.Helper()
	conn, err := p.dial()
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { conn.Close() })
	method, path := p.target(step)
	body := ""
	if step == "create" {
		body = p.body
	}
	lines := append([]string{method + " " + path + " HTTP/1.1", "Host: docker", fmt.Sprintf("Content-Length: %d", len(body))}, headers...)
	if _, err := io.WriteString(conn, strings.Join(lines, "\r\n")+"\r\n\r\n"+body); err != nil {
		p.t.Fatal(err)
	}
	return conn.(duplex)
}

// reply reads what the server put on the wire. The server answers 200 for a
// handler that returns without a word.
func (p *composePeer) reply(conn net.Conn) (status int, body string) {
	p.t.Helper()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, readAll(p.t, resp.Body)
}

// complete takes an attached job without output to its successful end. The
// client sends start or events first.
func (p *composePeer) complete(stream io.ReadWriteCloser, first string) {
	p.t.Helper()
	started := make(chan struct{})
	start := func() {
		defer close(started)
		p.read("start", 204)
	}
	if first == "start" {
		go start()
		synctest.Wait()
	}
	events := p.must("events", 200).Body
	if first == "events" {
		start()
	}
	<-started
	if got := readAll(p.t, stream); got != "" {
		p.t.Errorf("%q", got)
	}
	stream.Close()
	p.die(events, "0")
	p.read("inspect", 200)
	p.finished(nil)
}

// launch takes the job up to its run, with the start before the events.
func (p *composePeer) launch() (stream io.ReadWriteCloser, events io.ReadCloser) {
	p.t.Helper()
	p.read("create", 201)
	stream = p.attach()
	started := make(chan struct{})
	go func() {
		defer close(started)
		p.read("start", 204)
	}()
	synctest.Wait()
	events = p.must("events", 200).Body
	<-started
	// The start reply arrives just before the function starts.
	synctest.Wait()
	return stream, events
}

func (p *composePeer) die(events io.Reader, code string) {
	p.t.Helper()
	var e event
	if err := json.NewDecoder(events).Decode(&e); err != nil {
		p.t.Fatal(err)
	}
	a := e.Actor.Attributes
	if e.Type != "container" || e.Action != "die" || e.Actor.ID != p.job.id || e.Time == 0 || e.TimeNano/1e9 != e.Time ||
		a["exitCode"] != code || a["name"] != p.project.Name+"-hello-1" || a[serviceLabel] != "hello" || a[projectLabel] != p.project.Name {
		p.t.Fatalf("unexpected event: %+v", e)
	}
}

func (p *composePeer) finished(want error) {
	p.t.Helper()
	<-p.Done()
	if err := p.Err(); !errors.Is(err, want) {
		p.t.Fatal(err)
	}
	p.refuse(append([]string{"create", "attach", "events", "start"}, composeViews...)...)
}

const failedInspection = `{"message":"job failed"}` + "\n"

func TestComposeJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		p := serveCompose(t, t.Context(), func(context.Context) (Result, error) {
			calls.Add(1)
			time.Sleep(20 * time.Second)
			return Result{Stdout: []byte("out\x00\xff\n"), Stderr: []byte("diag\n"), ExitCode: 17}, nil
		})
		stream, events := p.launch()
		synctest.Wait()
		if got := p.read("inspect", 200); !strings.Contains(got, `"State":{"Status":"running","Running":true,"ExitCode":0}`) {
			t.Error(got)
		}
		if got := readAll(t, stream); got != "\x01\x00\x00\x00\x00\x00\x00\x06out\x00\xff\n\x02\x00\x00\x00\x00\x00\x00\x05diag\n" {
			t.Fatalf("%q", got)
		}
		// The client drops unread output after the exit. It must close its
		// side of the stream before it can hear about the exit.
		begin := time.Now()
		time.AfterFunc(printLimit-time.Second, func() { stream.Close() })
		p.die(events, "17")
		if got := time.Since(begin); got != printLimit-time.Second {
			t.Fatal("reported the exit before the client read the output", got)
		}
		synctest.Wait()
		select {
		case <-p.Done():
			t.Fatal("done before the client read the exit status")
		default:
		}
		if got := p.read("inspect", 200); !strings.Contains(got, `"State":{"Status":"exited","Running":false,"ExitCode":17}`) {
			t.Error(got)
		}
		if got := readAll(t, events); strings.TrimSpace(got) != "" {
			t.Errorf("%q", got)
		}
		p.finished(nil)
		if calls.Load() != 1 {
			t.Fatal(calls.Load())
		}
	})
}

func TestNewComposeJob(t *testing.T) {
	run := func(context.Context) (Result, error) { return Result{}, nil }
	for name, change := range map[string]func(*ComposeProject){
		"no project":        func(p *ComposeProject) { p.Name = "" },
		"project case":      func(p *ComposeProject) { p.Name = "Sample" },
		"project query":     func(p *ComposeProject) { p.Name = "a&b" },
		"project newline":   func(p *ComposeProject) { p.Name = "a\n" },
		"no directory":      func(p *ComposeProject) { p.Directory = "" },
		"relative":          func(p *ComposeProject) { p.Directory = "tmp/a" },
		"parent":            func(p *ComposeProject) { p.Directory = "/tmp/../a" },
		"trailing slash":    func(p *ComposeProject) { p.Directory = "/tmp/a/" },
		"control character": func(p *ComposeProject) { p.Directory = "/tmp/a\n" },
		"invalid text":      func(p *ComposeProject) { p.Directory = "/tmp/\xff" },
		"long directory":    func(p *ComposeProject) { p.Directory = "/" + strings.Repeat("a", 1024) },
		"no image":          func(p *ComposeProject) { p.Image = "" },
		"image name":        func(p *ComposeProject) { p.Image = "hello-world" },
		"short digest":      func(p *ComposeProject) { p.Image = p.Image[:70] },
		"digest newline":    func(p *ComposeProject) { p.Image += "\n" },
	} {
		project := sampleProject
		change(&project)
		if _, err := NewComposeJob(t.Context(), project, run); err == nil {
			t.Error("accepted", name)
		}
	}
	if _, err := NewComposeJob(t.Context(), sampleProject, nil); err == nil {
		t.Error("accepted a missing function")
	}
	a, b := newCompose(t, t.Context(), sampleProject, run), newCompose(t, t.Context(), sampleProject, run)
	if !idPattern.MatchString(a.job.id) || a.job.id == b.job.id {
		t.Error("repeated ID")
	}
}

// Two owners approve jobs with the same image and service. Neither handler
// accepts, shows or runs anything of the other.
func TestComposeOwners(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		other := sampleProject
		other.Name, other.Directory = "sf-other", "/private/tmp/sf-other"
		var peers [2]*composePeer
		for i, project := range []ComposeProject{sampleProject, other} {
			peers[i] = serveComposeJob(t, newCompose(t, t.Context(), project, func(context.Context) (Result, error) {
				return Result{Stdout: []byte(project.Name)}, nil
			}))
		}
		a, b := peers[0], peers[1]
		foreign := func() {
			t.Helper()
			for _, step := range append([]string{"create", "inspect", "attach", "events", "start", "stop", "list monitor"}, composeViews[2:]...) {
				method, path := b.target(step)
				resp, err := a.client.Do(a.request(method, path, ""))
				if err != nil {
					t.Fatal(err)
				}
				got := readAll(t, resp.Body)
				resp.Body.Close()
				if resp.StatusCode != 400 && resp.StatusCode != 501 || strings.Contains(got, b.project.Name) || strings.Contains(got, b.job.id) {
					t.Error(step, resp.Status, got)
				}
			}
			// The right name doesn't help with another directory.
			_, path := a.target("create")
			r := a.request("POST", path, composeBody(a.project.Name, b.project.Directory, a.project.Image))
			r.Header.Set("Content-Type", "application/json")
			resp, err := a.client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Error(resp.Status)
			}
		}
		foreign()
		streamB, eventsB := b.launch()
		foreign()
		streamA, eventsA := a.launch()
		for _, side := range []struct {
			*composePeer
			stream io.ReadCloser
			events io.Reader
		}{{a, streamA, eventsA}, {b, streamB, eventsB}} {
			if got := readAll(t, side.stream); len(got) < 8 || got[8:] != side.project.Name {
				t.Errorf("%q", got)
			}
			side.stream.Close()
			side.die(side.events, "0")
			side.read("inspect", 200)
			side.finished(nil)
		}
	})
}

// Two clients race for every step. Each step has one winner, and the function
// runs once.
func TestComposeCompeting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		p := serveCompose(t, t.Context(), func(context.Context) (Result, error) {
			calls.Add(1)
			return Result{}, nil
		})
		p.refuse("inspect", "attach", "events", "start", "stop")
		race := func(step string, status int) *http.Response {
			t.Helper()
			var won atomic.Pointer[http.Response]
			var clients sync.WaitGroup
			for range 8 {
				clients.Go(func() {
					resp, err := p.send(step)
					switch {
					case err != nil:
						t.Error(err)
					case resp.StatusCode == status && won.CompareAndSwap(nil, resp):
					default:
						if resp.StatusCode != 409 {
							t.Error(step, resp.Status)
						}
						resp.Body.Close()
					}
				})
			}
			clients.Wait()
			if won.Load() == nil {
				t.Fatal("nobody won", step)
			}
			return won.Load()
		}
		race("create", 201).Body.Close()
		p.refuse("events", "start")
		stream := race("attach", 101).Body
		events := race("events", 200).Body
		race("start", 204).Body.Close()
		if got := readAll(t, stream); got != "" {
			t.Errorf("%q", got)
		}
		stream.Close()
		p.die(events, "0")
		p.read("inspect", 200)
		p.finished(nil)
		if calls.Load() != 1 {
			t.Fatal(calls.Load())
		}
	})
}
