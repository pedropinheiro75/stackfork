//go:build linux || darwin

package guest

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
)

// CounterSHA256 pins the Linux arm64 visitapp built from the trusted fixture.
const CounterSHA256 = "570a8da757306b191b045c5fab3dcb4d8fec931abfd6486ec08bf9178a512a2f"

// CounterImage can only be used for the paired boot. In particular, callers
// cannot pass it to NewJobSupervisor as a one-shot command.
type CounterImage struct {
	program []byte
}

// LoadCounterImage takes a private copy before checking the executable.
func LoadCounterImage(program []byte) (CounterImage, error) {
	return loadCounterImage(program, CounterSHA256)
}

func loadCounterImage(program []byte, pin string) (CounterImage, error) {
	if len(program) == 0 || len(program) > 4<<20 {
		return CounterImage{}, errors.New("invalid counter size")
	}
	verified := bytes.Clone(program)
	if fmt.Sprintf("%x", sha256.Sum256(verified)) != pin {
		return CounterImage{}, errors.New("unexpected counter contents")
	}
	return CounterImage{program: verified}, nil
}
