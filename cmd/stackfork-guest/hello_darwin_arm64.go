//go:build enginevm

package main

import "flag"

const helloCommand = "serve-hello-owned"

// helloFlag adds the directory of the hello-world files to that command only.
// The value stays empty for every other one.
func helloFlag(command string, flags *flag.FlagSet) *string {
	blobs := new(string)
	if command == helloCommand {
		flags.Func("blobs", "directory of the three hello-world image files", func(dir string) error {
			if dir == "" || *blobs != "" {
				return flag.ErrHelp
			}
			*blobs = dir
			return nil
		})
	}
	return blobs
}
