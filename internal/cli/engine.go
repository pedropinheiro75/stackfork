package cli

import (
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
)

const (
	engineJobForm   = "engine serve-job BUNDLE SHA256 BOOT_INPUTS"
	engineHelloForm = "engine serve-hello BUNDLE SHA256 BOOT_INPUTS BLOBS"
	engineForms     = engineJobForm + "\n       stackfork " + engineHelloForm
)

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

// startEngine accepts two fixed forms. It checks every argument before it reads
// a file, and never looks for a checkout, a state directory or Docker. No error
// repeats an argument.
func startEngine(stdout io.Writer, args []string) (int, error) {
	form, count := engineForms, 0
	if args[0] == "engine" && len(args) > 1 {
		switch args[1] {
		case "serve-job":
			form, count = engineJobForm, 5
		case "serve-hello":
			form, count = engineHelloForm, 6
		}
	}
	if help := args[1:]; args[0] == "engine" && (isHelpRequest(help) && len(help) == 1 ||
		count != 0 && len(help) == 2 && isHelpRequest(help[1:])) {
		printFlaglessUsage(stdout, "engine", form)
		return 0, nil
	}
	usage := errors.New("usage: stackfork " + form)
	if count == 0 || len(args) != count || len(args[3]) != 64 || !cleanPath(args[2]) {
		return 2, usage
	}
	for _, path := range args[4:] {
		if !cleanPath(path) {
			return 2, usage
		}
	}
	pin, err := hex.DecodeString(args[3])
	if err != nil {
		return 2, errors.New("invalid guest job SHA-256")
	}
	if args[1] == "serve-hello" {
		return serveEngineHello(stdout, args[2], [32]byte(pin), args[4], args[5])
	}
	return serveEngineJob(stdout, args[2], [32]byte(pin), args[4])
}

func cleanPath(path string) bool { return filepath.IsAbs(path) && filepath.Clean(path) == path }
