//go:build enginevm && enginecli

package apple

import (
	"bufio"
	"context"
	"fmt"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

func (r *trialReader) renewSessions(ctx context.Context, t *testing.T, counts []int, checkpoint bool, out *bufio.Scanner, check func(uint64, recovery.Phase), inspect func() recovery.Disk, saved recovery.Disk) recovery.Disk {
	t.Helper()
	event := func(want string) {
		t.Helper()
		if !out.Scan() || out.Text() != want {
			t.Fatal("missing", want, out.Err())
		}
	}
	label := "first"
	stale := []string{"final", "warm"}
	for i, n := range counts {
		generation := uint64(i + 3)
		r.preference = "stackfork-reads-v2"
		r.read(ctx, t, label)
		event("warm")
		check(generation, recovery.Ready)
		stale = append(stale, label)
		r.preference = ""
		for j := 1; j < n; j++ {
			turn := fmt.Sprintf("warm-%d-%d", generation, j)
			r.wait(ctx, t, turn)
			r.refuse(ctx, t, 409, "", fmt.Sprintf("warm-%d-%d", generation-1, j))
			r.read(ctx, t, turn)
			stale = append(stale, turn)
		}
		if checkpoint && i == len(counts)-1 {
			// The original owner will print the receipt after closing the port.
			return saved
		}
		event("sleeping")
		check(generation, recovery.Sleeping)
		after := inspect()
		if after == saved {
			t.Fatal("disk generation did not advance")
		}
		saved = after
		label = fmt.Sprintf("next-%d", generation+1)
		r.wait(ctx, t, label)
		r.refuse(ctx, t, 409, "", label)
		r.preference = "stackfork-reads-v2"
		r.refuse(ctx, t, 409, "")
		for _, old := range stale {
			r.refuse(ctx, t, 409, "", old)
		}
		r.wait(ctx, t, label)
		check(generation, recovery.Sleeping)
		if inspect() != saved {
			t.Fatal("stale request changed the sleeping disk")
		}
		t.Logf("generation %d served %d distinct reads and slept", generation, n)
	}
	return saved
}
