//go:build linux

// This offline Linux fixture runs one build status operation per process.
package main

import (
	"os"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
)

func main() {
	store := buildstatus.Store{Dir: "/data", UID: 1001, GID: 1001}
	if len(os.Args) != 2 || os.Geteuid() != 1001 || os.Getegid() != 1001 ||
		store.Serve(os.Args[1], os.Stdin, os.Stdout) != nil {
		os.Exit(1)
	}
}
