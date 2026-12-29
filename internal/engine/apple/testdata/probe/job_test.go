package probe

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

const testJobImage = "sha256:approved"

var testJobResult = guest.JobResult{
	Stdout: bytes.Repeat([]byte("out\x00\xff\n"), 20_000), Stderr: bytes.Repeat([]byte("diag\r"), 20_000), ExitCode: 43,
}

type jobServer struct {
	host, guest net.Conn
	key         JobKey
	calls       int // Read only after done closes.
	err         error
	done        chan struct{}
}

func serveTestJob(t *testing.T, image string, run func(context.Context) (guest.JobResult, error)) *jobServer {
	t.Helper()
	s := &jobServer{key: NewJobKey(), done: make(chan struct{})}
	s.host, s.guest = net.Pipe()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	key := s.key
	go func() {
		defer close(s.done)
		s.err = ServeJob(ctx, s.guest, &key, image, func(ctx context.Context) (guest.JobResult, error) {
			s.calls++
			return run(ctx)
		})
		if s.err != nil {
			s.guest.Close()
		}
		if key != (JobKey{}) {
			s.err = errors.New("kept the job key")
		}
	}()
	t.Cleanup(func() {
		cancel()
		s.host.Close()
		s.guest.Close()
		<-s.done
	})
	return s
}

func approvedRun(context.Context) (guest.JobResult, error) { return testJobResult, nil }

// waitForHost is a job that only ends when the exchange cancels it.
func waitForHost(ctx context.Context) (guest.JobResult, error) {
	<-ctx.Done()
	return guest.JobResult{}, ctx.Err()
}

func empty(r guest.JobResult) bool { return r.Stdout == nil && r.Stderr == nil && r.ExitCode == 0 }

func TestJobExchange(t *testing.T) {
	for name, want := range map[string]guest.JobResult{
		"output": testJobResult,
		"limit":  {Stdout: make([]byte, guest.OutputLimit), Stderr: make([]byte, guest.OutputLimit), ExitCode: 255},
		"silent": {},
	} {
		t.Run(name, func(t *testing.T) {
			s := serveTestJob(t, testJobImage, func(context.Context) (guest.JobResult, error) { return want, nil })
			got, err := RequestJob(t.Context(), s.host, &s.key, testJobImage)
			<-s.done
			if err != nil || s.err != nil || s.calls != 1 {
				t.Fatal(err, s.err, s.calls)
			}
			if !bytes.Equal(got.Stdout, want.Stdout) || !bytes.Equal(got.Stderr, want.Stderr) || got.ExitCode != want.ExitCode {
				t.Fatal("changed result")
			}
			// The same wire must carry the control session afterwards.
			go s.guest.Write([]byte("x"))
			var next [1]byte
			if _, err := io.ReadFull(s.host, next[:]); err != nil || next[0] != 'x' {
				t.Fatal("the wire is unusable after the reply", err)
			}
			if _, err := RequestJob(t.Context(), s.host, &s.key, testJobImage); !errors.Is(err, ErrJob) {
				t.Fatal("repeated the request", err)
			}
		})
	}
}

func TestJobRequestRefusals(t *testing.T) {
	for _, name := range []string{"image", "key", "bytes"} {
		t.Run(name, func(t *testing.T) {
			s := serveTestJob(t, testJobImage, approvedRun)
			image := testJobImage
			switch name {
			case "image":
				image = "sha256:other"
			case "key":
				s.key[0] ^= 1
			}
			if name == "bytes" {
				if _, err := s.host.Write(make([]byte, 32+macSize)); err != nil {
					t.Fatal(err)
				}
			} else if result, err := RequestJob(t.Context(), s.host, &s.key, image); err == nil || !empty(result) {
				t.Fatal("got a result")
			}
			<-s.done
			if !errors.Is(s.err, ErrJob) || s.calls != 0 {
				t.Fatal("ran the job for a bad request", s.err, s.calls)
			}
		})
	}
}

// The host must refuse every reply that isn't complete and authentic.
func TestJobReplyRefusals(t *testing.T) {
	size := jobHeader + len(testJobResult.Stdout) + len(testJobResult.Stderr) + macSize
	for name, change := range map[string]func([]byte) []byte{
		"version":   func(b []byte) []byte { b[0]++; return b },
		"exit":      func(b []byte) []byte { b[1] = 0; return b },
		"reserved":  func(b []byte) []byte { b[3] = 1; return b },
		"split":     func(b []byte) []byte { b[7]--; b[11]++; return b },
		"length":    func(b []byte) []byte { b[4] = 0xff; return b },
		"stdout":    func(b []byte) []byte { b[jobHeader] ^= 1; return b },
		"stderr":    func(b []byte) []byte { b[size-macSize-1] ^= 1; return b },
		"mac":       func(b []byte) []byte { b[size-1] ^= 1; return b },
		"truncated": func(b []byte) []byte { return b[:size-1] },
		"empty":     func([]byte) []byte { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			s := serveTestJob(t, testJobImage, approvedRun)
			host, relay := net.Pipe()
			defer host.Close()
			go func() {
				defer relay.Close()
				io.CopyN(s.host, relay, 32+macSize)
				reply := make([]byte, size)
				if _, err := io.ReadFull(s.host, reply); err == nil {
					relay.Write(change(reply))
				}
			}()
			if result, err := RequestJob(t.Context(), host, &s.key, testJobImage); err == nil || !empty(result) {
				t.Fatal("accepted a changed reply")
			}
		})
	}
	t.Run("replayed", func(t *testing.T) {
		// A complete reply to one challenge can't answer another one, even
		// with the same key.
		s := serveTestJob(t, testJobImage, approvedRun)
		challenge := []byte("the challenge of another request")
		if _, err := s.host.Write(append(challenge, s.key.mac("request", testJobImage, challenge)...)); err != nil {
			t.Fatal(err)
		}
		reply := make([]byte, size)
		if _, err := io.ReadFull(s.host, reply); err != nil {
			t.Fatal(err)
		}
		host, relay := net.Pipe()
		defer host.Close()
		go func() {
			defer relay.Close()
			io.CopyN(io.Discard, relay, 32+macSize)
			relay.Write(reply)
		}()
		if result, err := RequestJob(t.Context(), host, &s.key, testJobImage); !errors.Is(err, ErrJob) || !empty(result) {
			t.Fatal("accepted a reply to another challenge", err)
		}
	})
}

func TestJobInterrupted(t *testing.T) {
	t.Run("failed_run", func(t *testing.T) {
		private := errors.New("private")
		s := serveTestJob(t, testJobImage, func(context.Context) (guest.JobResult, error) { return testJobResult, private })
		if result, err := RequestJob(t.Context(), s.host, &s.key, testJobImage); err == nil || !empty(result) {
			t.Fatal("got a result from a failed run")
		}
		<-s.done
		if !errors.Is(s.err, private) {
			t.Fatal(s.err)
		}
	})
	t.Run("large_output", func(t *testing.T) {
		s := serveTestJob(t, testJobImage, func(context.Context) (guest.JobResult, error) {
			return guest.JobResult{Stdout: make([]byte, guest.OutputLimit+1)}, nil
		})
		if result, err := RequestJob(t.Context(), s.host, &s.key, testJobImage); err == nil || !empty(result) {
			t.Fatal("got too much output")
		}
	})
	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		s := serveTestJob(t, testJobImage, func(call context.Context) (guest.JobResult, error) {
			cancel()
			return waitForHost(call)
		})
		if result, err := RequestJob(ctx, s.host, &s.key, testJobImage); !errors.Is(err, context.Canceled) || !empty(result) {
			t.Fatal("canceled request", err)
		}
		<-s.done
		if s.err == nil || s.calls != 1 {
			t.Fatal("the run outlived its host", s.err)
		}
	})
	t.Run("extra_input", func(t *testing.T) {
		s := serveTestJob(t, testJobImage, waitForHost)
		var challenge [32]byte
		request := append(challenge[:], s.key.mac("request", testJobImage, challenge[:])...)
		if _, err := s.host.Write(append(request, 1)); err != nil {
			t.Fatal(err)
		}
		<-s.done
		if s.err == nil || s.calls != 1 {
			t.Fatal("kept running after more input", s.err)
		}
	})
}
