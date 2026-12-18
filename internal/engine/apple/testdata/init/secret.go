package main

import (
	"errors"
	"os"
	"syscall"
)

const fixtureMarker = "disposable sample"

func assertCleared(value []byte) {
	for _, b := range value {
		if b != 0 {
			panic("staging buffer retained")
		}
	}
}

func checkSecret(allowed bool) {
	const path = "/run/secrets/sample"
	info, err := os.Lstat(path)
	if !allowed {
		if !os.IsNotExist(err) {
			panic("unexpected secret mount")
		}
		return
	}
	check(err)
	st := info.Sys().(*syscall.Stat_t)
	if info.Mode() != 0400 || st.Uid != 1001 || st.Gid != 1001 {
		panic("wrong secret owner or mode")
	}
	var fs syscall.Statfs_t
	check(syscall.Statfs(path, &fs))
	const required = syscall.MS_RDONLY | syscall.MS_NODEV | syscall.MS_NOSUID | syscall.MS_NOEXEC
	if fs.Type != 0x01021994 || fs.Flags&required != required {
		panic("unexpected secret filesystem")
	}
	data, err := os.ReadFile(path)
	check(err)
	if string(data) != fixtureMarker {
		panic("wrong synthetic file")
	}
	clear(data)
	if err := os.WriteFile(path, []byte("changed"), 0600); !errors.Is(err, syscall.EROFS) {
		panic("secret file was not read-only")
	}
}
