// Docker entry point for the handoff test. The test compiles this file
// beside a private copy of the guest API with its main function renamed.
package main

import (
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

func main() {
	require(os.Getuid() == 1001 && os.Getgid() == 1001)
	path, err := os.ReadFile("/path")
	require(err == nil && len(path) > 1)
	var mu sync.Mutex
	server := http.Server{Addr: ":18080", ReadTimeout: 3 * time.Second, WriteTimeout: 3 * time.Second, IdleTimeout: 3 * time.Second}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.RequestURI != string(path) {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_, err := os.Lstat(valuePath)
		switch r.Method {
		case http.MethodPut:
			data, readErr := io.ReadAll(io.LimitReader(r.Body, 33))
			if _, decodeErr := hex.DecodeString(string(data)); readErr != nil || len(data) != 32 || decodeErr != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if !os.IsNotExist(err) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			storeValue(data)
		case http.MethodGet:
			if os.IsNotExist(err) {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		io.WriteString(w, readValue())
	})
	require(server.ListenAndServe() == nil)
}
