//go:build enginevm

package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"
)

// slowReader stands in for a full stdout pipe. A line gets out only after the
// reader has made room for it.
type slowReader struct{ room time.Duration }

func (r *slowReader) WriteString(line string) (int, error) {
	time.Sleep(r.room)
	return len(line), nil
}

// TestIdleOutputDeadlines uses a fake clock and no guest, URL or real pipe.
func TestIdleOutputDeadlines(t *testing.T) {
	const (
		ms      = time.Millisecond
		trial   = 70 * time.Second
		blocked = time.Hour
	)
	// The helper gives up a line if the wait ends before there is room.
	type line struct{ room, wait time.Duration }
	for _, c := range []struct {
		name  string
		boot  time.Duration // before the first line
		lines []line
	}{
		{"first line blocked", 10 * time.Second, []line{{blocked, 3000 * ms}}},
		{"first line delayed and second blocked", 10 * time.Second, []line{{2800 * ms, 2800 * ms}, {blocked, 200 * ms}}},
		{"later lines delayed and last one blocked", 10 * time.Second, []line{
			{1400 * ms, 1400 * ms}, {1400 * ms, 1400 * ms},
			{2800 * ms, 2800 * ms}, {2800 * ms, 2800 * ms}, {blocked, 3000 * ms},
		}},
		{"trial ends during the second line", trial - time.Second, []line{{600 * ms, 600 * ms}, {blocked, 400 * ms}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// The clock stops with this function. Let an abandoned write
				// finish first.
				defer time.Sleep(blocked)
				ctx, cancel := context.WithTimeout(context.Background(), trial)
				defer cancel()
				reader := &slowReader{}
				out := &idleOutput{ctx: ctx, file: reader}
				time.Sleep(c.boot)
				for i, l := range c.lines {
					reader.room = l.room
					began := time.Now()
					_, err := fmt.Fprintln(out, "line", i+1)
					if waited := time.Since(began); waited != l.wait {
						t.Fatalf("line %d waited %v, want %v", i+1, waited, l.wait)
					}
					if l.wait == l.room {
						if err != nil {
							t.Fatalf("line %d failed: %v", i+1, err)
						}
					} else if !errors.Is(err, errOutput) || !errors.Is(err, context.DeadlineExceeded) {
						t.Fatalf("line %d was not given up at a deadline: %v", i+1, err)
					}
				}
			})
		})
	}
}
