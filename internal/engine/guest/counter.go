//go:build linux || darwin

package guest

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
)

// CounterSHA256 pins the Linux arm64 visitapp built from the trusted fixture.
const CounterSHA256 = "e64a584b84f16a9a54e9cab5807e2549e34ec7d6b18cffd1ac8a5b7f102b89d5"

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
