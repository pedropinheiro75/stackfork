//go:build enginevm

// Command stackfork-guest checks a disposable checkout for the Apple VM trial.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple"
)

func main() {
	check := flag.NewFlagSet("check", flag.ContinueOnError)
	check.SetOutput(io.Discard)
	var kernel string
	check.Func("boot-inputs", "directory of pinned Linux boot files", func(dir string) error {
		if dir == "" || kernel != "" {
			return flag.ErrHelp
		}
		kernel = dir
		return nil
	})
	if len(os.Args) < 2 || os.Args[1] != "check" || check.Parse(os.Args[2:]) != nil || check.NArg() != 2 {
		fmt.Fprintln(os.Stderr, "usage: stackfork-guest check [-boot-inputs DIR] ROOT STATE_DIR")
		os.Exit(2)
	}
	port, err := apple.CheckPrepared(check.Arg(0), check.Arg(1))
	if err != nil {
		fmt.Fprintln(os.Stderr, "checkout does not match the prepared API trial")
		os.Exit(1)
	}
	if kernel != "" {
		exe, err := os.Executable()
		if err != nil || apple.CheckBundle(filepath.Dir(exe), kernel) != nil {
			fmt.Fprintln(os.Stderr, "guest boot files do not match the trial build")
			os.Exit(1)
		}
		fmt.Println("verified guest boot files")
	}
	fmt.Printf("prepared api on 127.0.0.1:%d\n", port)
}
