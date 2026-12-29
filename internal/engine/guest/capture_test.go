package guest

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func startCapture(t *testing.T) (*capture, *outputEnds) {
	t.Helper()
	c, ends, err := outputPipes()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.stop()
		ends.close()
	})
	return c, ends
}

func write(t *testing.T, file *os.File, data []byte) {
	t.Helper()
	if n, err := file.Write(data); err != nil || n != len(data) {
		t.Fatal(n, err)
	}
}

func budget(t *testing.T, limit time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	t.Cleanup(cancel)
	return ctx
}

// One writer fills each pipe in turn. It would block forever if either
// stream had to end before the other one is read.
func TestCapture(t *testing.T) {
	c, ends := startCapture(t)
	block := bytes.Repeat([]byte("\x00\xff\r\nx"), 40_000)
	for range 2 {
		write(t, ends[0], block)
		write(t, ends[1], block[1:])
	}
	if err := ends.close(); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := c.wait(budget(t, 5*time.Second))
	if err != nil || !bytes.Equal(stdout, append(block[:len(block):len(block)], block...)) ||
		!bytes.Equal(stderr, append(block[1:len(block):len(block)], block[1:]...)) {
		t.Fatal(len(stdout), len(stderr), err)
	}
}

func TestCaptureLimit(t *testing.T) {
	for i, name := range []string{"stdout", "stderr"} {
		t.Run(name, func(t *testing.T) {
			c, ends := startCapture(t)
			write(t, ends[i], make([]byte, OutputLimit))
			ends.close()
			stdout, stderr, err := c.wait(budget(t, 5*time.Second))
			if err != nil || len(stdout)+len(stderr) != OutputLimit {
				t.Fatal("refused output at the limit", err)
			}

			c, ends = startCapture(t)
			write(t, ends[i], []byte(strings.Repeat("private", OutputLimit/7+1)[:OutputLimit+1]))
			select {
			case <-c.failed:
			case <-time.After(5 * time.Second):
				t.Fatal("no notice while the job was still running")
			}
			<-c.done // Both read ends are closed by now.
			// Neither stream may keep the job writing after the refusal.
			for _, end := range ends {
				if _, err := end.Write([]byte("more")); err == nil {
					t.Fatal("kept reading after the limit")
				}
			}
			stdout, stderr, err = c.wait(budget(t, 5*time.Second))
			if !errors.Is(err, errOutput) || stdout != nil || stderr != nil || strings.Contains(err.Error(), "private") {
				t.Fatal("accepted too much output")
			}
		})
	}
}

// lateTimer is a context whose deadline has passed before its timer fires.
type lateTimer struct{ context.Context }

func (lateTimer) Deadline() (time.Time, bool) { return time.Now().Add(-time.Second), true }

// Complete streams don't count once the context has ended. Both channels are
// ready here, so repeat each case to cover either choice of the select.
func TestCaptureEnded(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want error
	}{
		{"canceled", canceled, context.Canceled},
		{"expired", expired, context.DeadlineExceeded},
		{"late_timer", lateTimer{t.Context()}, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 128 {
				c, ends := startCapture(t)
				write(t, ends[0], []byte("private"))
				write(t, ends[1], []byte("private"))
				if err := ends.close(); err != nil {
					t.Fatal(err)
				}
				select {
				case <-c.done:
				case <-time.After(5 * time.Second):
					t.Fatal("the streams did not end")
				}
				stdout, stderr, err := c.wait(tc.ctx)
				if stdout != nil || stderr != nil || !errors.Is(err, errOutput) || !errors.Is(err, tc.want) {
					t.Fatalf("returned %d and %d bytes after the context ended: %v", len(stdout), len(stderr), err)
				}
				if strings.Contains(err.Error(), "private") {
					t.Fatal("the error contains output")
				}
			}
		})
	}
}

// A write end that stays open means the stream isn't complete, even if all
// the bytes so far have arrived.
func TestCaptureIncomplete(t *testing.T) {
	c, ends := startCapture(t)
	write(t, ends[0], []byte("partial"))
	ends[1].Close()
	stdout, stderr, err := c.wait(budget(t, 50*time.Millisecond))
	if !errors.Is(err, errOutput) || !errors.Is(err, context.DeadlineExceeded) || stdout != nil || stderr != nil {
		t.Fatal("accepted an open stream", err)
	}

	c, _ = startCapture(t)
	c.stop()
	if stdout, stderr, err := c.wait(t.Context()); !errors.Is(err, errOutput) || stdout != nil || stderr != nil {
		t.Fatal("accepted a stopped capture", err)
	}
}
