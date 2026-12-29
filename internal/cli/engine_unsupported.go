//go:build !darwin || !arm64

package cli

import (
	"errors"
	"io"
)

func serveEngineJob(io.Writer, string, [32]byte, string) (int, error) {
	return 1, errors.New("engine serve-job requires an Apple silicon Mac")
}

func serveEngineHello(io.Writer, string, [32]byte, string, string) (int, error) {
	return 1, errors.New("engine serve-hello requires an Apple silicon Mac")
}
