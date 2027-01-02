package guest

import (
	"context"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"
)

func usageFiles() fstest.MapFS {
	return fstest.MapFS{
		"cgroup.events": {Data: []byte("populated 0\nfrozen 0\n")},
		"cpu.stat":      {Data: []byte("user_usec 19\nusage_usec 23\nsystem_usec 4\n")},
		"memory.peak":   {Data: []byte("40960\n")},
	}
}

func TestJobUsage(t *testing.T) {
	for _, file := range []string{"cgroup.events", "memory.peak", "cpu.stat"} {
		group := usageFiles()
		delete(group, file)
		if got := finalUsage(t.Context(), group); got != (JobUsage{}) {
			t.Fatal("accepted missing", file, got)
		}
	}
	for _, tc := range []struct{ file, data string }{
		{"cgroup.events", "frozen 0\n"},
		{"cgroup.events", "populated 2\n"},
		{"cgroup.events", "populated 0\npopulated 1\n"},
		{"cpu.stat", "usage_usec 0\n"},
		{"cpu.stat", "user_usec 23\n"},
		{"cpu.stat", "usage_usec 1\nusage_usec 2\n"},
		{"cpu.stat", "usage_usec 1 2\n"},
		{"cpu.stat", "usage_usec -2\n"},
		{"cpu.stat", "usage_usec 18446744073709551616\n"},
		{"memory.peak", "40960\n1\n"},
		{"memory.peak", "max\n"},
		{"memory.peak", "0\n"},
	} {
		group := usageFiles()
		group[tc.file].Data = []byte(tc.data)
		if got := finalUsage(t.Context(), group); got != (JobUsage{}) {
			t.Fatal(tc, got)
		}
	}
}

type drainingGroup struct {
	fstest.MapFS
	reads int
}

func (g *drainingGroup) ReadFile(name string) ([]byte, error) {
	if name == "cgroup.events" {
		g.reads++
		if g.reads == 1 {
			return []byte("populated 1\n"), nil
		}
		g.MapFS["cpu.stat"].Data = []byte("usage_usec 91\n")
	}
	return g.MapFS.ReadFile(name)
}

func TestJobUsageDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		group := &drainingGroup{MapFS: usageFiles()}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if got := finalUsage(ctx, group); got != (JobUsage{PeakBytes: 40960, CPUUsec: 91}) || group.reads != 2 || ctx.Err() != nil {
			t.Fatal(got, group.reads, ctx.Err())
		}
		busy := usageFiles()
		busy["cgroup.events"].Data = []byte("populated 1\n")
		deadline, _ := ctx.Deadline()
		if got := finalUsage(ctx, busy); got != (JobUsage{}) || time.Now().Before(deadline) {
			t.Fatal(got, time.Now(), deadline)
		}
	})
}
