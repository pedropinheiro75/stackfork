// Package guest supervises trusted processes in a private Linux test VM.
// Resource limits do not provide a sandbox for untrusted commands.
package guest

import "errors"

// Budget limits CPU in millicores, memory in bytes and tasks including threads.
type Budget struct {
	CPU, Memory, Tasks uint64
}

func (b Budget) reserve(n Budget) (Budget, error) {
	// The 100 ms CFS period requires at least 1 ms of quota. Compare
	// before subtracting so large inputs cannot wrap the available pool.
	if n.CPU < 10 || n.Memory == 0 || n.Memory%4096 != 0 || n.Tasks == 0 ||
		n.CPU > b.CPU || n.Memory > b.Memory || n.Tasks > b.Tasks {
		return b, errors.New("invalid or unavailable guest budget")
	}
	return Budget{b.CPU - n.CPU, b.Memory - n.Memory, b.Tasks - n.Tasks}, nil
}

func (b Budget) release(n Budget) Budget {
	return Budget{b.CPU + n.CPU, b.Memory + n.Memory, b.Tasks + n.Tasks}
}
