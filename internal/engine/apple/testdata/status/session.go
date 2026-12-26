//go:build darwin || linux

package main

import (
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
)

type exchange struct {
	input, output *os.File
}

func (p exchange) close() {
	p.input.Close()
	p.output.Close()
}

func prepared(mode string, store buildstatus.Store) bool {
	info, err := os.Lstat(store.Dir)
	if err != nil || info.Mode() != os.ModeDir|0700 {
		return false
	}
	st := info.Sys().(*syscall.Stat_t)
	if st.Uid != store.UID || st.Gid != store.GID {
		return false
	}
	if _, err := os.Lstat(filepath.Join(store.Dir, "pending")); !os.IsNotExist(err) {
		return false
	}
	switch mode {
	case "status:create":
		_, err := os.Lstat(filepath.Join(store.Dir, "value"))
		return os.IsNotExist(err)
	case "status:resume", "status:restore":
		_, err := store.Open()
		return err == nil
	}
	return false
}

func (p exchange) challenge() bool {
	defer p.close()
	token, err := io.ReadAll(io.LimitReader(p.input, 33))
	if err != nil || len(token) != 32 {
		return false
	}
	b, err := hex.DecodeString(string(token))
	if err != nil || hex.EncodeToString(b) != string(token) {
		return false
	}
	reply := "status:" + string(token)
	n, err := p.output.WriteString(reply)
	return err == nil && n == len(reply)
}

// Close each reply before waiting on the next slot. The supervisor waits
// for EOF on single exchanges and never sends a write on a restored job.
func serve(mode string, store buildstatus.Store, ready *os.File, write, read, probe exchange) {
	defer ready.Close()
	defer read.close()
	if !prepared(mode, store) {
		write.close()
		probe.close()
		return
	}
	creating := mode == "status:create"
	if !creating {
		write.close()
	}
	if n, err := ready.Write([]byte{1}); err != nil || n != 1 {
		if creating {
			write.close()
		}
		probe.close()
		return
	}
	if !probe.challenge() {
		if creating {
			write.close()
		}
		return
	}
	if creating {
		err := store.Serve("create", write.input, write.output)
		write.close()
		if err != nil {
			return
		}
	}
	op := "read"
	if mode == "status:restore" {
		op = "series"
	}
	// A failed read ends this session without replaying a request.
	_ = store.Serve(op, read.input, read.output)
}
