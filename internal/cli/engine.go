package cli

import (
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
	"slices"
)

const engineUsage = "engine serve-job BUNDLE SHA256 BOOT_INPUTS"

// runEngine prints its own error, because stderr can be a stalled pipe. A
// blocked write loses the message, but never the exit status. It gets the whole
// command line, so that a global flag can't be ignored in silence.
func runEngine(stdout, stderr io.Writer, args []string) int {
	code, err := startEngine(stdout, args)
	if err != nil {
		writeGuestStatus(stderr, "stackfork: "+err.Error()+"\n")
		return 1
	}
	return code
}

// startEngine accepts one fixed form. It checks every argument before it reads
// a file, and never looks for a checkout, a state directory or Docker. No error
// repeats an argument.
func startEngine(stdout io.Writer, args []string) (int, error) {
	if help := args[1:]; args[0] == "engine" && (isHelpRequest(help) && len(help) == 1 ||
		len(help) == 2 && help[0] == "serve-job" && isHelpRequest(help[1:])) {
		printFlaglessUsage(stdout, "engine", engineUsage)
		return 0, nil
	}
	if len(args) != 5 || !slices.Equal(args[:2], []string{"engine", "serve-job"}) || len(args[3]) != 64 ||
		!cleanPath(args[2]) || !cleanPath(args[4]) {
		return 2, errors.New("usage: stackfork " + engineUsage)
	}
	pin, err := hex.DecodeString(args[3])
	if err != nil {
		return 2, errors.New("invalid guest job SHA-256")
	}
	return serveEngineJob(stdout, args[2], [32]byte(pin), args[4])
}

func cleanPath(path string) bool { return filepath.IsAbs(path) && filepath.Clean(path) == path }
