package guest

import (
	"context"
	"io/fs"
	"strconv"
	"strings"
	"time"
)

// JobUsage is the peak memory charge and cumulative CPU time of one job
// and its descendants. An empty result means accounting was unavailable.
type JobUsage struct {
	PeakBytes uint64
	CPUUsec   uint64
}

// finalUsage runs after cgroup.kill. The leader's wait status alone does
// not tell us whether its descendants have stopped consuming resources.
func finalUsage(ctx context.Context, group fs.FS) JobUsage {
	for contextErr(ctx) == nil {
		populated, ok := counter(group, "cgroup.events", "populated")
		if !ok || populated > 1 {
			return JobUsage{}
		}
		if populated == 0 {
			peak, ok := counter(group, "memory.peak", "")
			if !ok || peak == 0 {
				return JobUsage{}
			}
			cpu, ok := counter(group, "cpu.stat", "usage_usec")
			if !ok || cpu == 0 || contextErr(ctx) != nil {
				return JobUsage{}
			}
			return JobUsage{PeakBytes: peak, CPUUsec: cpu}
		}
		select {
		case <-ctx.Done():
			return JobUsage{}
		case <-time.After(5 * time.Millisecond):
		}
	}
	return JobUsage{}
}

// Scalar files have one value. For keyed files allow additional counters
// in any order, but require exactly one value for the requested key.
func counter(group fs.FS, file, key string) (uint64, bool) {
	data, err := fs.ReadFile(group, file)
	if err != nil {
		return 0, false
	}
	var value string
	for line := range strings.SplitSeq(strings.TrimSuffix(string(data), "\n"), "\n") {
		if key != "" {
			name, rest, ok := strings.Cut(line, " ")
			if name != key {
				continue
			}
			if !ok {
				return 0, false
			}
			line = rest
		}
		if value != "" || line == "" {
			return 0, false
		}
		value = line
	}
	n, err := strconv.ParseUint(value, 10, 64)
	return n, err == nil
}
