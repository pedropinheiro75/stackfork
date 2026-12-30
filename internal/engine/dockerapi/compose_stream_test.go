package dockerapi

import (
	"context"
	"errors"
	"io"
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

// Compose sends start and events together. In either order, the function runs
// only after the client can see the exit.
func TestComposeOrder(t *testing.T) {
	for _, first := range []string{"start", "events"} {
		t.Run(first, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				p := serveCompose(t, t.Context(), func(context.Context) (Result, error) {
					calls.Add(1)
					return Result{}, nil
				})
				p.read("create", 201)
				stream := p.attach()
				var events io.Reader
				started := make(chan struct{})
				start := func() {
					defer close(started)
					p.read("start", 204)
				}
				if first == "events" {
					events = p.must("events", 200).Body
				} else {
					go start()
				}
				// Longer than the server's own timeouts.
				time.Sleep(3 * time.Second)
				if calls.Load() != 0 {
					t.Fatal("ran too early")
				}
				if first == "events" {
					start()
				} else {
					select {
					case <-started:
						t.Fatal("confirmed the start without an event stream")
					default:
					}
					events = p.must("events", 200).Body
				}
				<-started
				readAll(t, stream)
				stream.Close()
				p.die(events, "0")
				p.read("inspect", 200)
				p.finished(nil)
				if calls.Load() != 1 {
					t.Fatal(calls.Load())
				}
			})
		})
	}
}

func TestComposeSetupLimit(t *testing.T) {
	for _, last := range []string{"create", "attach", "start", "events"} {
		t.Run(last, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := serveCompose(t, t.Context(), unexpectedRun(t))
				begin := time.Now()
				p.read("create", 201)
				if last != "create" {
					stream := p.attach()
					defer func() {
						if got := readAll(t, stream); got != "" {
							t.Errorf("%q", got)
						}
					}()
				}
				switch last {
				case "start":
					// The client must not hear that the container started.
					p.refuse("start")
				case "events":
					events := p.must("events", 200).Body
					p.die(events, "125")
					if got := p.read("inspect", 500); got != failedInspection {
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

func TestComposeFailure(t *testing.T) {
	private := errors.New("private detail")
	out := Result{Stdout: []byte("partial"), Stderr: []byte("lost")}
	for _, tc := range []struct {
		name   string
		result Result
		err    error
		client func(io.ReadWriteCloser)
		want   error
		delay  time.Duration
	}{
		{"function", out, private, nil, private, 0},
		{"stdout", Result{Stdout: make([]byte, outputLimit+1)}, nil, nil, errOutput, 0},
		{"stderr", Result{Stderr: make([]byte, outputLimit+1)}, nil, nil, errOutput, 0},
		{"stalled stream", out, nil, func(io.ReadWriteCloser) {}, os.ErrDeadlineExceeded, printLimit},
		// The function takes a second, so these happen while it runs.
		{"closed stream", out, nil, func(s io.ReadWriteCloser) { s.Close() }, errClient, 0},
		{"half-closed stream", out, nil, func(s io.ReadWriteCloser) { s.(duplex).CloseWrite() }, errClient, 0},
		{"input", out, nil, func(s io.ReadWriteCloser) { s.Write([]byte("x")) }, errInput, 0},
		{"partial stream", out, nil, func(s io.ReadWriteCloser) {
			io.CopyN(io.Discard, s, 15)
			s.Close()
		}, nil, 0},
		{"open stream", out, nil, func(s io.ReadWriteCloser) { io.Copy(io.Discard, s) }, errPrinted, printLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := serveCompose(t, t.Context(), func(ctx context.Context) (Result, error) {
					select {
					case <-ctx.Done():
					case <-time.After(time.Second):
					}
					return tc.result, tc.err
				})
				p.read("create", 201)
				// Keep the connection itself. The client's reply body hides its
				// half close.
				conn := p.upgrade()
				defer conn.Close()
				events := p.must("events", 200).Body
				p.read("start", 204)
				begin := time.Now()
				if tc.client != nil {
					tc.client(conn)
				} else if got := readAll(t, conn); got != "" {
					t.Errorf("%q", got)
				}
				p.die(events, "125")
				if got := time.Since(begin); got > time.Second+tc.delay || got < tc.delay {
					t.Error(got)
				}
				// The client learns nothing about the reason.
				if got := p.read("inspect", 500); got != failedInspection {
					t.Error(got)
				}
				<-p.Done()
				if tc.want == nil {
					if p.Err() == nil {
						t.Error("accepted partial output")
					}
					return
				}
				p.finished(tc.want)
			})
		})
	}
}

// upgrade attaches without an HTTP client.
func (p *composePeer) upgrade() duplex {
	p.t.Helper()
	conn, err := p.dial()
	if err != nil {
		p.t.Fatal(err)
	}
	p.upgradeOn(conn)
	return conn.(duplex)
}

// upgradeOn attaches on a connection that the server already has.
func (p *composePeer) upgradeOn(conn net.Conn) {
	p.t.Helper()
	_, path := p.target("attach")
	if _, err := io.WriteString(conn, "POST "+path+" HTTP/1.1\r\nHost: docker\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: 0\r\n\r\n"); err != nil {
		p.t.Fatal(err)
	}
	reply := make([]byte, len(attachReply))
	if _, err := io.ReadFull(conn, reply); err != nil || string(reply) != attachReply {
		p.t.Fatalf("%v %q", err, reply)
	}
}

// The job must not count as a success when the client leaves before it has
// read the exit status, even though it has read all output.
func TestComposeReceipt(t *testing.T) {
	for _, tc := range []struct {
		name string
		want time.Duration
	}{{"lost", 0}, {"silent", socketLimit}} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := serveCompose(t, t.Context(), func(context.Context) (Result, error) { return Result{Stdout: []byte("out")}, nil })
				stream, events := p.launch()
				defer events.Close()
				readAll(t, stream)
				stream.Close()
				p.die(events, "0")
				begin := time.Now()
				if tc.name == "lost" {
					events.Close()
				}
				<-p.Done()
				if got := time.Since(begin); got != tc.want {
					t.Error(got)
				}
				p.finished(errReceipt)
			})
		})
	}
}

func TestComposeDisconnect(t *testing.T) {
	for _, stage := range []string{"before start", "running"} {
		t.Run(stage, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var running atomic.Bool
				p := serveCompose(t, t.Context(), func(ctx context.Context) (Result, error) {
					running.Store(true)
					<-ctx.Done()
					return Result{}, ctx.Err()
				})
				p.read("create", 201)
				stream := p.attach()
				defer stream.Close()
				events := p.must("events", 200).Body
				if stage == "running" {
					p.read("start", 204)
				}
				synctest.Wait()
				begin := time.Now()
				events.Close()
				p.finished(errClient)
				if running.Load() != (stage == "running") || time.Since(begin) != 0 {
					t.Error(running.Load(), time.Since(begin))
				}
			})
		})
	}
	// A lost start request leaves the job to the client that still waits.
	t.Run("held start", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := serveCompose(t, t.Context(), func(context.Context) (Result, error) { return Result{}, nil })
			p.read("create", 201)
			stream := p.attach()
			ctx, cancel := context.WithCancel(t.Context())
			method, path := p.target("start")
			lost := make(chan error, 1)
			go func() {
				_, err := p.client.Do(p.request(method, path, "").WithContext(ctx))
				lost <- err
			}()
			synctest.Wait()
			cancel()
			if err := <-lost; !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			synctest.Wait()
			events := p.must("events", 200).Body
			p.read("start", 204)
			readAll(t, stream)
			stream.Close()
			p.die(events, "0")
			p.read("inspect", 200)
			p.finished(nil)
		})
	})
}

func TestComposeStop(t *testing.T) {
	// Compose closes its event stream just before it sends stop.
	t.Run("running", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var returned atomic.Bool
			p := serveCompose(t, t.Context(), func(ctx context.Context) (Result, error) {
				<-ctx.Done()
				time.Sleep(2 * time.Second)
				returned.Store(true)
				return Result{Stdout: []byte("late")}, nil
			})
			stream, events := p.launch()
			events.Close()
			synctest.Wait()
			// The client looks for the container before it stops it.
			if got := p.read("list monitor", 200); !strings.Contains(got, p.job.id) || !strings.Contains(got, `"State":"`) {
				t.Error(got)
			}
			p.read("stop", 204)
			if !returned.Load() {
				t.Error("confirmed a stop while the function ran")
			}
			if got := readAll(t, stream); got != "" {
				t.Errorf("%q", got)
			}
			p.read("stop", 204)
			p.finished(errClient)
		})
	})
	// In a terminal, Compose keeps the event stream and reads the final state.
	t.Run("watched", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := serveCompose(t, t.Context(), func(ctx context.Context) (Result, error) {
				<-ctx.Done()
				return Result{Stdout: []byte("late")}, nil
			})
			stream, events := p.launch()
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				p.read("stop", 204)
			}()
			p.die(events, "125")
			if got := p.read("inspect", 500); got != `{"message":"job was stopped"}`+"\n" {
				t.Error(got)
			}
			<-stopped
			if got := readAll(t, stream); got != "" {
				t.Errorf("%q", got)
			}
			p.finished(errStopped)
		})
	})
	t.Run("slow function", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			p := serveCompose(t, t.Context(), func(context.Context) (Result, error) {
				<-release
				return Result{}, nil
			})
			_, events := p.launch()
			events.Close()
			synctest.Wait()
			begin := time.Now()
			if got := p.read("stop", 500); got != `{"message":"job is still stopping"}`+"\n" || time.Since(begin) != socketLimit {
				t.Error(got, time.Since(begin))
			}
			select {
			case <-p.Done():
				t.Error("done before the function returned")
			default:
			}
			close(release)
			p.read("stop", 204)
			p.finished(errClient)
		})
	})
	t.Run("created", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := serveCompose(t, t.Context(), unexpectedRun(t))
			p.refuse("stop") // There is no container yet, so nothing changes.
			p.read("create", 201)
			p.read("stop", 204)
			p.finished(errStopped)
		})
	})
}

func TestComposeRunLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := serveCompose(t, t.Context(), func(ctx context.Context) (Result, error) {
			<-ctx.Done()
			return Result{Stdout: []byte("late")}, nil
		})
		stream, events := p.launch()
		begin := time.Now()
		if got := readAll(t, stream); got != "" {
			t.Errorf("%q", got)
		}
		p.die(events, "125")
		if got := time.Since(begin); got != runLimit {
			t.Error(got)
		}
		p.read("inspect", 500)
		p.finished(errRun)
	})
}

func TestComposeRetire(t *testing.T) {
	t.Run("unused", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			p := serveCompose(t, t.Context(), unexpectedRun(t))
			p.Withdraw()
			p.finished(ErrWithdrawn)
			p.refuse("list monitor", "inspect", "stop")
		})
	})
	t.Run("running", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			p := serveCompose(t, ctx, func(ctx context.Context) (Result, error) {
				cancel()
				<-ctx.Done()
				return Result{Stdout: []byte("late")}, nil
			})
			stream, events := p.launch()
			if got := readAll(t, stream); got != "" {
				t.Errorf("%q", got)
			}
			p.die(events, "125")
			p.read("inspect", 500)
			p.finished(context.Canceled)
		})
	})
}

// wholeConn hides the one-way close of its connection.
type wholeConn struct{ net.Conn }

// Without a one-way close, the job can't tell when the client has all output.
func TestComposeWholeClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := serveCompose(t, t.Context(), func(context.Context) (Result, error) { return Result{Stdout: []byte("out")}, nil })
		p.read("create", 201)
		client, server := newDuplex()
		p.listener.conns <- wholeConn{server}
		defer client.Close()
		_, path := p.target("attach")
		io.WriteString(client, "POST "+path+" HTTP/1.1\r\nHost: docker\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: 0\r\n\r\n")
		if _, err := io.ReadFull(client, make([]byte, len(attachReply))); err != nil {
			t.Fatal(err)
		}
		events := p.must("events", http.StatusOK).Body
		p.read("start", 204)
		if got := readAll(t, client); !strings.HasSuffix(got, "out") {
			t.Errorf("%q", got)
		}
		p.die(events, "125")
		p.read("inspect", 500)
		p.finished(errHalf)
	})
}

const stoppedInspection = `{"message":"job was stopped"}` + "\n"

// closingConn replaces the one-way close of its connection.
type closingConn struct {
	net.Conn
	closeWrite func() error
}

func (c closingConn) CloseWrite() error { return c.closeWrite() }

// The end of the job closes the stream, and that breaks a delivery in
// progress. The owner must get the reason for the end, not the broken stream.
func TestComposeInterruptedDelivery(t *testing.T) {
	for _, point := range []string{"output", "one-way close", "client close"} {
		for _, tc := range []struct {
			name, reply string
			want        error
		}{
			{"stop", stoppedInspection, errStopped},
			{"lost events", failedInspection, errClient},
			{"owner", failedInspection, context.Canceled},
		} {
			t.Run(point+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					p := serveCompose(t, ctx, func(context.Context) (Result, error) { return Result{Stdout: []byte("output")}, nil })
					p.read("create", 201)
					client, server := newDuplex()
					defer client.Close()
					var conn net.Conn = server
					if point == "one-way close" {
						conn = closingConn{server, func() error {
							<-p.job.ctx.Done()
							return net.ErrClosed
						}}
					}
					p.listener.conns <- conn
					p.upgradeOn(client)
					events := p.must("events", 200).Body
					p.read("start", 204)
					if point != "output" {
						if _, err := io.CopyN(io.Discard, client, int64(8+len("output"))); err != nil {
							t.Fatal(err)
						}
					}
					synctest.Wait() // The delivery waits at the chosen point.
					var stop sync.WaitGroup
					switch tc.name {
					case "stop":
						stop.Go(func() {
							p.read("stop", 204)
							select {
							case <-p.Done():
							default:
								t.Error("confirmed the stop before the cleanup")
							}
						})
						p.die(events, "125")
					case "lost events":
						events.Close()
						<-p.Done()
					case "owner":
						cancel()
						p.die(events, "125")
					}
					if got := p.read("inspect", 500); got != tc.reply {
						t.Error(got)
					}
					stop.Wait()
					if got := readAll(t, client); got != "" {
						t.Errorf("%q", got)
					}
					p.finished(tc.want)
				})
			})
		}
	}
}

// A stop that comes after the job has its result can't replace that result.
func TestComposeLateStop(t *testing.T) {
	private, broken := errors.New("private detail"), errors.New("close failed")
	for _, tc := range []struct {
		name          string
		failure, want error
		read          bool
	}{
		{"function", private, private, false},
		{"unread output", nil, os.ErrDeadlineExceeded, false},
		{"one-way close", nil, broken, true},
		{"success", nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := serveCompose(t, t.Context(), func(context.Context) (Result, error) { return Result{Stdout: []byte("output")}, tc.failure })
				p.read("create", 201)
				client, server := newDuplex()
				defer client.Close()
				var conn net.Conn = server
				if tc.want == broken {
					conn = closingConn{server, func() error { return broken }}
				}
				p.listener.conns <- conn
				p.upgradeOn(client)
				events := p.must("events", 200).Body
				p.read("start", 204)
				if tc.read {
					readAll(t, client)
					client.Close()
				}
				code, status, reply := "125", 500, failedInspection
				if tc.want == nil {
					code, status, reply = "0", 200, `"Status":"exited","Running":false,"ExitCode":0`
				}
				p.die(events, code)
				var stop sync.WaitGroup
				stop.Go(func() { p.read("stop", 204) })
				synctest.Wait()
				if got := p.read("inspect", status); !strings.Contains(got, reply) {
					t.Error(got)
				}
				stop.Wait()
				p.finished(tc.want)
			})
		})
	}
}
