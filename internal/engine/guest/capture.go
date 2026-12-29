package guest

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"time"
)

// OutputLimit applies to each output stream of a job.
const OutputLimit = 1 << 20

var errOutput = errors.New("guest job output is incomplete or too large")

// JobResult is the complete output of a job that exited on its own.
type JobResult struct {
	Stdout, Stderr []byte
	ExitCode       uint8
}

// capture drains both output pipes from the start of a job, so a full pipe
// on one stream can't block the other. Its errors never contain output.
type capture struct {
	files  [2]*os.File
	data   [2][]byte
	done   chan struct{} // Closes after both readers return.
	failed chan struct{} // Closes when a stream breaks, or on stop.
	once   sync.Once
}

// outputEnds holds the write ends that belong in one child only. The
// supervisor must close its own copies, or the streams never end.
type outputEnds [2]*os.File

func (e *outputEnds) close() error { return errors.Join(e[0].Close(), e[1].Close()) }

func outputPipes() (*capture, *outputEnds, error) {
	stdout, sendOut, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	stderr, sendErr, err := os.Pipe()
	if err != nil {
		return nil, nil, errors.Join(err, stdout.Close(), sendOut.Close())
	}
	c := &capture{files: [2]*os.File{stdout, stderr}, done: make(chan struct{}), failed: make(chan struct{})}
	var readers sync.WaitGroup
	for i, file := range c.files {
		readers.Go(func() {
			data, err := io.ReadAll(io.LimitReader(file, OutputLimit+1))
			if err != nil || len(data) > OutputLimit {
				c.stop()
				return
			}
			c.data[i] = data
		})
	}
	go func() {
		readers.Wait()
		close(c.done)
	}()
	return c, &outputEnds{sendOut, sendErr}, nil
}

// stop closes the read ends. A job that still writes gets a broken pipe.
func (c *capture) stop() {
	c.once.Do(func() {
		close(c.failed)
		c.files[0].Close()
		c.files[1].Close()
	})
}

// contextErr reports why ctx no longer allows a result. A deadline counts from
// the moment it passes, even if the context's own timer is late.
func contextErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

// wait returns both streams once every write end is closed. It returns no
// output after ctx ends, even if both streams are complete. Call it once.
func (c *capture) wait(ctx context.Context) (stdout, stderr []byte, err error) {
	defer c.stop()
	select {
	case <-c.done:
	case <-ctx.Done():
		c.stop()
		<-c.done
	}
	// Both channels can be ready, and select then picks either one.
	if err := contextErr(ctx); err != nil {
		return nil, nil, errors.Join(errOutput, err)
	}
	select {
	case <-c.failed:
		return nil, nil, errOutput
	default:
		return c.data[0], c.data[1], nil
	}
}
