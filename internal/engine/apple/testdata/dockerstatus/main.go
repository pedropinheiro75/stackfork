//go:build darwin || linux

// The Docker side of the shared build status test. The test gives this
// process exclusive use of a fresh volume and a private request path.
package main

import (
	"bytes"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
)

func main() {
	path, err := os.ReadFile("/path")
	if err != nil || len(path) < 2 || path[0] != '/' || os.Geteuid() != 1001 || os.Getegid() != 1001 {
		os.Exit(1)
	}
	store := buildstatus.Store{Dir: "/data", UID: 1001, GID: 1001}
	server := http.Server{
		Addr: ":18080", Handler: handler(string(path), store),
		ReadTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second, IdleTimeout: 3 * time.Second,
		MaxHeaderBytes: 4096,
	}
	if server.ListenAndServe() != nil {
		os.Exit(1)
	}
}

func handler(path string, store buildstatus.Store) http.Handler {
	var mu sync.Mutex
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != path {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var op string
		var input []byte
		switch r.Method {
		case http.MethodGet:
			op = "read"
			raw := r.Header.Get("X-Challenge")
			decoded, err := hex.DecodeString(raw)
			if len(r.Header.Values("X-Challenge")) != 1 || err != nil || len(raw) != buildstatus.RecordSize || hex.EncodeToString(decoded) != raw {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			input = []byte(raw)
		case http.MethodPut:
			op = "create"
			raw, err := io.ReadAll(io.LimitReader(r.Body, buildstatus.RecordSize+1))
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if _, err := buildstatus.ParseRecord(string(raw)); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			input = raw
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}

		mu.Lock()
		defer mu.Unlock()
		_, before := os.Lstat(filepath.Join(store.Dir, "value"))
		var reply bytes.Buffer
		if err := store.Serve(op, bytes.NewReader(input), &reply); err != nil {
			// Only a known prior record makes a failed create a conflict.
			code := http.StatusInternalServerError
			if op == "read" && os.IsNotExist(before) {
				code = http.StatusNotFound
			} else if op == "create" && before == nil {
				code = http.StatusConflict
			}
			w.WriteHeader(code)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Write(reply.Bytes())
	})
}
