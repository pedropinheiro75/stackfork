package dockerapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var testImage = "local.invalid/task@sha256:" + strings.Repeat("1", 64)

// pipeListener keeps the real HTTP server and client in memory.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "pipe", Net: "unix"} }

func (l *pipeListener) dial() (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.conns <- server:
		return client, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

// createBody is the client's create request for a console size.
func createBody(image, console string) string {
	return createProfile(image) + console + createTail
}

type jobPeer struct {
	*Job
	image    string
	console  string
	t        *testing.T
	listener *pipeListener
	client   *http.Client
}

// serveJob needs a synctest bubble. Its cleanup also proves that the job
// settles, whatever stage the test left it in. It then waits for the server:
// after an unread request body, net/http sleeps before it closes the
// connection, and a bubble can't end with a sleeping goroutine.
func serveJob(t *testing.T, ctx context.Context, run func(context.Context) (Result, error)) *jobPeer {
	t.Helper()
	job, err := NewJob(ctx, testImage, run)
	if err != nil {
		t.Fatal(err)
	}
	return servePeer(t, job, testImage)
}

// servePeer is serveJob for a job that already exists.
func servePeer(t *testing.T, job *Job, image string) *jobPeer {
	t.Helper()
	l := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	// These timeouts are shorter than a job. It must set its own.
	server := &http.Server{Handler: job, ReadTimeout: time.Second, WriteTimeout: time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	var serving sync.WaitGroup
	server.ConnState = func(_ net.Conn, state http.ConnState) {
		switch state {
		case http.StateNew:
			serving.Add(1)
		case http.StateClosed, http.StateHijacked: // The job closes a hijacked connection.
			serving.Done()
		}
	}
	serving.Go(func() { server.Serve(l) })
	transport := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return l.dial() }}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		server.Close()
		<-job.Done()
		serving.Wait()
	})
	return &jobPeer{Job: job, image: image, console: "0,0", t: t, listener: l, client: &http.Client{Transport: transport}}
}

func (p *jobPeer) path(step string) string {
	if step == "create" {
		return prefix + "/containers/create"
	}
	return prefix + "/containers/" + p.id + map[string]string{
		"attach": "/attach?stderr=1&stdout=1&stream=1", "wait": "/wait?condition=removed", "start": "/start"}[step]
}

func (p *jobPeer) request(path string, body []byte) *http.Request {
	p.t.Helper()
	r, err := http.NewRequestWithContext(p.t.Context(), "POST", "http://docker"+path, bytes.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	return r
}

func (p *jobPeer) send(step string) (*http.Response, error) {
	var body []byte
	if step == "create" {
		body = []byte(createBody(p.image, p.console))
	}
	r := p.request(p.path(step), body)
	switch step {
	case "create":
		r.Header.Set("Content-Type", "application/json")
	case "attach":
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "tcp")
	}
	return p.client.Do(r)
}

// stall sends a request and leaves its reply unread.
func (p *jobPeer) stall(step, body string) net.Conn {
	p.t.Helper()
	conn, err := p.listener.dial()
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() { conn.Close() })
	upgrade := ""
	if step == "attach" {
		upgrade = "Connection: Upgrade\r\nUpgrade: tcp\r\n"
	}
	if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: docker\r\n%sContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", p.path(step), upgrade, len(body), body); err != nil {
		p.t.Fatal(err)
	}
	// Return only after the reply is on its way.
	synctest.Wait()
	return conn
}

func (p *jobPeer) must(step string, status int) *http.Response {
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

func (p *jobPeer) create() {
	p.t.Helper()
	resp := p.must("create", 201)
	defer resp.Body.Close()
	var v struct {
		ID       string `json:"Id"`
		Warnings []string
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil || !idPattern.MatchString(v.ID) || v.ID != p.id || v.Warnings == nil {
		p.t.Fatal(v, err)
	}
}

func (p *jobPeer) attach() io.ReadCloser {
	p.t.Helper()
	resp := p.must("attach", 101)
	if got := resp.Header.Get("Content-Type"); got != "application/vnd.docker.multiplexed-stream" {
		p.t.Fatal(got)
	}
	return resp.Body
}

// wait returns once the headers arrive, as the Docker client does.
func (p *jobPeer) wait() io.ReadCloser {
	p.t.Helper()
	return p.must("wait", 200).Body
}

func (p *jobPeer) start() {
	p.t.Helper()
	p.must("start", 204).Body.Close()
}

func (p *jobPeer) refuse(steps ...string) {
	p.t.Helper()
	for _, step := range steps {
		p.must(step, 409).Body.Close()
	}
}

func (p *jobPeer) finished(want error) {
	p.t.Helper()
	<-p.Done()
	if err := p.Err(); !errors.Is(err, want) {
		p.t.Fatal(err)
	}
	p.refuse("create", "attach", "wait", "start")
}

// pending checks that the job still has work after everything else stopped.
func (p *jobPeer) pending() {
	p.t.Helper()
	synctest.Wait()
	select {
	case <-p.Done():
		p.t.Error("done before the handler returned")
	default:
	}
}

func readAll(t *testing.T, r io.Reader) string {
	t.Helper()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

const failedReply = `{"StatusCode":125,"Error":{"Message":"job failed"}}` + "\n"

func unexpectedRun(t *testing.T) func(context.Context) (Result, error) {
	return func(context.Context) (Result, error) {
		t.Error("the job ran")
		return Result{}, nil
	}
}

func TestJob(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		p := serveJob(t, t.Context(), func(context.Context) (Result, error) {
			calls.Add(1)
			time.Sleep(20 * time.Second)
			return Result{Stdout: []byte("out\x00\xff\n"), Stderr: []byte("diag\n"), ExitCode: 17}, nil
		})
		p.create()
		stream := p.attach()
		reply := p.wait()
		p.start()
		if got := readAll(t, stream); got != "\x01\x00\x00\x00\x00\x00\x00\x06out\x00\xff\n\x02\x00\x00\x00\x00\x00\x00\x05diag\n" {
			t.Fatalf("%q", got)
		}
		if got := readAll(t, reply); got != `{"StatusCode":17}`+"\n" {
			t.Fatal(got)
		}
		p.finished(nil)
		if calls.Load() != 1 {
			t.Fatal(calls.Load())
		}
	})
}

func TestJobOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		p := serveJob(t, t.Context(), func(context.Context) (Result, error) {
			calls.Add(1)
			return Result{}, nil
		})
		// Competing and early requests must not disturb the admitted job.
		p.refuse("attach", "wait", "start")
		p.create()
		p.refuse("create", "wait", "start")
		stream := p.attach()
		p.refuse("create", "attach", "start")
		reply := p.wait()
		p.refuse("create", "attach", "wait")
		var started, refused atomic.Int32
		var clients sync.WaitGroup
		for range 8 {
			clients.Go(func() {
				resp, err := p.send("start")
				if err != nil {
					t.Error(err)
					return
				}
				resp.Body.Close()
				switch resp.StatusCode {
				case 204:
					started.Add(1)
				case 409:
					refused.Add(1)
				}
			})
		}
		clients.Wait()
		if started.Load() != 1 || refused.Load() != 7 {
			t.Fatal(started.Load(), refused.Load())
		}
		if got := readAll(t, stream) + readAll(t, reply); got != `{"StatusCode":0}`+"\n" {
			t.Fatalf("%q", got)
		}
		p.finished(nil)
		if calls.Load() != 1 {
			t.Fatal(calls.Load())
		}
	})
}

// Another client can send wait and start before an earlier reply arrives.
// The function must not run until attach and wait have both been answered.
func TestJobReplyOrder(t *testing.T) {
	for _, step := range []string{"attach", "wait"} {
		t.Run(step, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				p := serveJob(t, t.Context(), func(context.Context) (Result, error) {
					calls.Add(1)
					return Result{Stdout: []byte("out")}, nil
				})
				p.create()
				var stream, reply io.Reader
				if step == "wait" {
					stream = p.attach()
				}
				conn := p.stall(step, "")
				if step == "attach" {
					reply = p.wait()
				}
				p.start()
				synctest.Wait()
				if calls.Load() != 0 {
					t.Fatal("the job ran before the reply arrived")
				}
				buffered := bufio.NewReader(conn)
				resp, err := http.ReadResponse(buffered, nil)
				if err != nil {
					t.Fatal(err)
				}
				if step == "attach" {
					stream = buffered
				} else {
					reply = resp.Body
				}
				if got := readAll(t, stream) + readAll(t, reply); got != "\x01\x00\x00\x00\x00\x00\x00\x03out"+`{"StatusCode":0}`+"\n" {
					t.Fatalf("%q", got)
				}
				p.finished(nil)
				if calls.Load() != 1 {
					t.Fatal(calls.Load())
				}
			})
		})
	}
	t.Run("attach never arrives", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := serveJob(t, t.Context(), unexpectedRun(t))
			p.create()
			p.stall("attach", "")
			reply := p.wait()
			p.start()
			if got := readAll(t, reply); got != failedReply {
				t.Error(got)
			}
			p.finished(os.ErrDeadlineExceeded)
		})
	})
}

func TestJobRoutes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := serveJob(t, t.Context(), unexpectedRun(t))
		p.create()
		own := prefix + "/containers/" + p.id
		for path, status := range map[string]int{
			own + "/attach": 501,
			own + "/attach?stdout=1&stderr=1&stream=1":         400,
			own + "/attach?stderr=1&stdin=1&stdout=1&stream=1": 400,
			own + "/wait":                     501,
			own + "/wait?condition=next-exit": 400,
			own + "/start?":                   400,
			own + "/%73tart":                  400,
			own + "/kill?signal=INT":          400,
			own[:len(own)-52] + "/start":      501,
			prefix + "/images/create":         501,
			"/containers/create":              501,
		} {
			resp, err := p.client.Do(p.request(path, nil))
			if err != nil {
				t.Fatal(path, err)
			}
			resp.Body.Close()
			if resp.StatusCode != status {
				t.Error(path, resp.Status)
			}
		}
		// A request with a body or an upgrade can't take a stage either.
		stream := p.attach()
		for _, change := range []func(*http.Request){
			func(r *http.Request) { r.Body, r.ContentLength = io.NopCloser(strings.NewReader("x")), 1 },
			func(r *http.Request) { r.Body, r.ContentLength = io.NopCloser(strings.NewReader("x")), -1 },
			func(r *http.Request) { r.Header.Set("Connection", "Upgrade"); r.Header.Set("Upgrade", "tcp") },
		} {
			r := p.request(p.path("wait"), nil)
			change(r)
			resp, err := p.client.Do(r)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Error(resp.Status)
			}
		}
		stream.Close()
	})
}

func TestJobSetupLimit(t *testing.T) {
	for stage, name := range []string{"created", "attached", "waiting"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := serveJob(t, t.Context(), unexpectedRun(t))
				begin := time.Now()
				p.create()
				if stage > 0 {
					stream := p.attach()
					defer func() {
						if got := readAll(t, stream); got != "" {
							t.Errorf("%q", got)
						}
					}()
				}
				if stage > 1 {
					if got := readAll(t, p.wait()); got != failedReply {
						t.Error(got)
					}
				}
				<-p.Done()
				if got := time.Since(begin); got != setupLimit {
					t.Error(got)
				}
				p.finished(errSetup)
			})
		})
	}
}

func TestJobRunLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		p := serveJob(t, t.Context(), func(ctx context.Context) (Result, error) {
			<-ctx.Done()
			<-release // The client must not wait for a function that is slow to stop.
			return Result{Stdout: []byte("late")}, nil
		})
		p.create()
		stream := p.attach()
		reply := p.wait()
		begin := time.Now()
		p.start()
		if got := readAll(t, stream) + readAll(t, reply); got != failedReply {
			t.Errorf("%q", got)
		}
		if got := time.Since(begin); got != runLimit {
			t.Error(got)
		}
		synctest.Wait()
		select {
		case <-p.Done():
			t.Error("done before the function returned")
		default:
		}
		close(release)
		p.finished(errRun)
	})
}

func TestJobDisconnect(t *testing.T) {
	t.Run("before start", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := serveJob(t, t.Context(), unexpectedRun(t))
			p.create()
			stream := p.attach()
			defer stream.Close()
			p.wait().Close()
			p.finished(errClient)
		})
	})
	t.Run("running", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			running := make(chan struct{})
			p := serveJob(t, t.Context(), func(ctx context.Context) (Result, error) {
				close(running)
				<-ctx.Done()
				return Result{}, ctx.Err()
			})
			p.create()
			stream := p.attach()
			defer stream.Close()
			reply := p.wait()
			p.start()
			<-running
			reply.Close()
			p.finished(errClient)
		})
	})
}

// A client that vanishes before a reply leaves the job consumed, not run.
func TestJobLostReply(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := serveJob(t, t.Context(), unexpectedRun(t))
			p.stall("create", createBody(testImage, "0,0")).Close()
			p.finished(io.ErrClosedPipe)
		})
	})
	t.Run("start", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := serveJob(t, t.Context(), unexpectedRun(t))
			p.create()
			stream := p.attach()
			reply := p.wait()
			p.stall("start", "").Close()
			if got := readAll(t, stream) + readAll(t, reply); got != failedReply {
				t.Errorf("%q", got)
			}
			p.finished(io.ErrClosedPipe)
		})
	})
}

// A canceled job isn't done while an accepted request is still sending its
// reply. A client that never reads the reply can't hold the job for long.
func TestJobBlockedReply(t *testing.T) {
	for _, step := range []string{"create", "start"} {
		for _, read := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s read=%t", step, read), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					p := serveJob(t, ctx, unexpectedRun(t))
					body, status := createBody(testImage, "0,0"), 201
					var output, reply io.Reader = strings.NewReader(""), strings.NewReader(failedReply)
					if step == "start" {
						p.create()
						output, reply = p.attach(), p.wait()
						body, status = "", 204
					}
					begin := time.Now()
					conn := p.stall(step, body)
					cancel()
					// The waiting client gets its error without a delay.
					if got := readAll(t, output) + readAll(t, reply); got != failedReply {
						t.Errorf("%q", got)
					}
					if got := time.Since(begin); got != 0 {
						t.Error(got)
					}
					p.pending()
					var want time.Duration
					if read {
						resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
						if err != nil {
							t.Fatal(err)
						}
						if resp.StatusCode != status {
							t.Error(resp.Status)
						}
						if got := readAll(t, resp.Body); step == "create" && !strings.Contains(got, p.id) {
							t.Error(got)
						}
					} else {
						want = socketLimit
					}
					<-p.Done()
					if got := time.Since(begin); got != want {
						t.Error(got)
					}
					p.finished(context.Canceled)
				})
			})
		}
	}
}

func TestJobFailure(t *testing.T) {
	private := errors.New("private detail")
	for _, tc := range []struct {
		name   string
		result Result
		err    error
		client func(io.ReadCloser)
		want   error
	}{
		{"function", Result{Stdout: []byte("partial")}, private, nil, private},
		{"stdout", Result{Stdout: make([]byte, outputLimit+1)}, nil, nil, errOutput},
		{"stderr", Result{Stderr: make([]byte, outputLimit+1)}, nil, nil, errOutput},
		{"closed stream", Result{Stdout: []byte("lost")}, nil, func(s io.ReadCloser) { s.Close() }, io.ErrClosedPipe},
		{"stalled stream", Result{Stdout: []byte("stuck")}, nil, func(io.ReadCloser) {}, os.ErrDeadlineExceeded},
		{"partial stream", Result{Stdout: []byte("partial"), Stderr: []byte("lost")}, nil, func(s io.ReadCloser) {
			io.CopyN(io.Discard, s, 15)
			s.Close()
		}, io.ErrClosedPipe},
		// The client gets a frame header, then the end of the stream. It
		// reads the reply only after that end.
		{"late reader", Result{Stdout: []byte("partial")}, nil, func(s io.ReadCloser) {
			io.CopyN(io.Discard, s, 8)
			time.Sleep(socketLimit + time.Second)
			io.Copy(io.Discard, s)
		}, os.ErrDeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := serveJob(t, t.Context(), func(context.Context) (Result, error) { return tc.result, tc.err })
				p.create()
				stream := p.attach()
				defer stream.Close()
				reply := p.wait()
				p.start()
				if tc.client != nil {
					tc.client(stream)
				} else if got := readAll(t, stream); got != "" {
					t.Errorf("%q", got)
				}
				if got := readAll(t, reply); got != failedReply {
					t.Error(got)
				}
				p.finished(tc.want)
			})
		})
	}
}

func TestJobRetire(t *testing.T) {
	t.Run("unused", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			p := serveJob(t, ctx, unexpectedRun(t))
			cancel()
			p.finished(context.Canceled)
		})
	})
	t.Run("running", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			p := serveJob(t, ctx, func(ctx context.Context) (Result, error) {
				cancel()
				<-ctx.Done()
				return Result{Stdout: []byte("late")}, nil
			})
			p.create()
			stream := p.attach()
			reply := p.wait()
			p.start()
			if got := readAll(t, stream) + readAll(t, reply); got != failedReply {
				t.Errorf("%q", got)
			}
			p.finished(context.Canceled)
		})
	})
}

// An owner stops waiting for a client. This can't end a job that a client has
// already created, even when both happen at the same time.
func TestJobWithdraw(t *testing.T) {
	t.Run("unused", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := serveJob(t, t.Context(), unexpectedRun(t))
			p.Withdraw()
			p.finished(ErrWithdrawn)
			p.Withdraw()
			p.finished(ErrWithdrawn)
		})
	})
	t.Run("created", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := serveJob(t, t.Context(), func(context.Context) (Result, error) { return Result{ExitCode: 3}, nil })
			p.create()
			p.Withdraw()
			stream, reply := p.attach(), p.wait()
			p.start()
			p.Withdraw()
			if got := readAll(t, stream) + readAll(t, reply); got != `{"StatusCode":3}`+"\n" {
				t.Fatalf("%q", got)
			}
			p.finished(nil)
		})
	})
	t.Run("together", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := serveJob(t, t.Context(), unexpectedRun(t))
			go p.Withdraw()
			resp, err := p.send("create")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			switch resp.StatusCode {
			case 201:
				p.finished(errSetup)
			case 409:
				p.finished(ErrWithdrawn)
			default:
				t.Fatal(resp.Status)
			}
		})
	})
}
