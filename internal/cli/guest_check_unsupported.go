//go:build !darwin || !arm64

package cli

import (
	"errors"
	"io"
)

func prepareGuestAPI(io.Writer, string) (int, error) {
	return 1, errors.New("the guest API trial requires an Apple silicon Mac")
}

func checkGuestAPI(io.Writer, string, string) (int, error) {
	return 1, errors.New("the guest API trial requires an Apple silicon Mac")
}

func prepareGuestStatus(io.Writer, string) (int, error) {
	return 1, errors.New("the guest status trial requires an Apple silicon Mac")
}

func checkGuestStatus(io.Writer, string, string) (int, error) {
	return 1, errors.New("the guest status trial requires an Apple silicon Mac")
}

func createGuestStatus(io.Writer, string, string, string, [32]byte, string) (int, error) {
	return 1, errors.New("the guest status trial requires an Apple silicon Mac")
}

func readGuestStatus(io.Writer, string, string, string, [32]byte, string) (int, error) {
	return 1, errors.New("the guest status trial requires an Apple silicon Mac")
}

func serveGuestStatus(io.Writer, string, string, string, [32]byte, string, int, bool, bool) (int, error) {
	return 1, errors.New("the guest status trial requires an Apple silicon Mac")
}

func probeGuestAPI(io.Writer, string, string, string, [32]byte, string, guestTrial) (int, error) {
	return 1, errors.New("the guest API trial requires an Apple silicon Mac")
}

func pairGuestAPI(io.Writer, [4]string, string, [32]byte, string, string, int) (int, error) {
	return 1, errors.New("the guest API trial requires an Apple silicon Mac")
}
