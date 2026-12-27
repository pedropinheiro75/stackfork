package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
)

const (
	guestStatusRecordOption = "--guest-status-record"

	// guestStatusRecordLimit applies to the input, and again to each write.
	guestStatusRecordLimit = 5 * time.Second

	guestStatusLongestLine = len("ffffffffffff 4294967295 passed\n")
)

var errGuestStatusLine = errors.New("invalid guest status line")

// isGuestStatusRecord also matches a glued value and a wrong number of
// dashes, so that no other parser can repeat the value in its error. A name
// without a dash can be the value of a global flag, so it never matches.
func isGuestStatusRecord(arg string) bool {
	name, _, _ := strings.Cut(arg, "=")
	return strings.HasPrefix(name, "-") && strings.TrimLeft(name, "-") == strings.TrimLeft(guestStatusRecordOption, "-")
}

// runGuestStatusRecord encodes the fields of one build. It works offline on
// every platform and touches no project or state.
func runGuestStatusRecord(args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if !slices.Equal(args, []string{"doctor", guestStatusRecordOption}) {
		return 2, errors.New("usage: stackfork doctor " + guestStatusRecordOption)
	}
	// Without this, a closed stdout pipe ends the process before it can say
	// that the record was not printed.
	_, stop := signal.NotifyContext(context.Background(), syscall.SIGPIPE)
	defer stop()
	return printGuestStatusRecord(stdin, stdout, stderr), nil
}

// printGuestStatusRecord writes only the record to stdout. It prints its own
// error, because stderr can be the same stalled pipe. No message includes
// the input or an underlying error.
func printGuestStatusRecord(stdin io.Reader, stdout, stderr io.Writer) int {
	failure := "guest status record not prepared. Send REVISION BUILD RESULT as one line and close the input within five seconds"
	record, err := readGuestStatusLine(stdin)
	if err == nil {
		failure = "guest status record not printed. Discard any output"
		err = writeGuestStatus(stdout, record)
	}
	if err != nil {
		writeGuestStatus(stderr, "stackfork: "+failure+"\n")
		return 1
	}
	return 0
}

// readGuestStatusLine waits for one line and EOF, then encodes its fields.
func readGuestStatusLine(in io.Reader) (string, error) {
	var data []byte
	err := limitGuestStatus(func() (err error) {
		// The extra byte is enough to refuse any longer input.
		data, err = io.ReadAll(io.LimitReader(in, int64(guestStatusLongestLine)+1))
		return err
	})
	if err != nil {
		return "", err // leave data alone, a late read can still set it
	}
	line, ended := strings.CutSuffix(string(data), "\n")
	fields := strings.Split(line, " ")
	if !ended || len(fields) != 3 {
		return "", errGuestStatusLine
	}
	build, err := strconv.ParseUint(fields[1], 10, 32)
	if err != nil || strconv.FormatUint(build, 10) != fields[1] {
		return "", errGuestStatusLine
	}
	return buildstatus.Record{Revision: fields[0], Build: uint32(build), Result: fields[2]}.Encode()
}

func writeGuestStatus(out io.Writer, text string) error {
	return limitGuestStatus(func() error {
		n, err := io.WriteString(out, text)
		if err == nil && n != len(text) {
			err = io.ErrShortWrite
		}
		return err
	})
}

// limitGuestStatus stops waiting for a blocked call at the limit. The call
// keeps its goroutine until the process exits, because an inherited pipe may
// have no deadline.
func limitGuestStatus(call func() error) error {
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		return err
	case <-time.After(guestStatusRecordLimit):
		return os.ErrDeadlineExceeded
	}
}
