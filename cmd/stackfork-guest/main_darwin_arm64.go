//go:build enginevm

// Command stackfork-guest checks a disposable checkout for the Apple VM trial.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple"
)

func main() {
	check := flag.NewFlagSet("check", flag.ContinueOnError)
	check.SetOutput(io.Discard)
	if len(os.Args) < 2 || os.Args[1] != "check" || check.Parse(os.Args[2:]) != nil || check.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: stackfork-guest check ROOT STATE_DIR")
		os.Exit(2)
	}
	port, err := apple.CheckPrepared(check.Arg(0), check.Arg(1))
	if err != nil {
		fmt.Fprintln(os.Stderr, "checkout does not match the prepared API trial")
		os.Exit(1)
	}
	fmt.Printf("prepared api on 127.0.0.1:%d\n", port)
}
