//go:build !darwin || !arm64

package cli

import (
	"errors"
	"io"
)

func checkGuestAPI(io.Writer, string, string) (int, error) {
	return 1, errors.New("the guest API trial requires an Apple silicon Mac")
}

func probeGuestAPI(io.Writer, string, string, string, [32]byte, string, guestTrial) (int, error) {
	return 1, errors.New("the guest API trial requires an Apple silicon Mac")
}
