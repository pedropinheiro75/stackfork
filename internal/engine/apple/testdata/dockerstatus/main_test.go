//go:build darwin || linux

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
)

func TestDockerStatus(t *testing.T) {
	dir := t.TempDir()
	if os.Chmod(dir, 0700) != nil {
		t.Fatal("cannot set up the test volume")
	}
	// The volume can inherit its group from the temporary directory.
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal("cannot inspect the test volume")
	}
	st := info.Sys().(*syscall.Stat_t)
	store := buildstatus.Store{Dir: dir, UID: st.Uid, GID: st.Gid}
	const path = "/test"
	const record = "01011a2b3c4d5e6f0000000100000000"
	const challenge = "0123456789abcdef0123456789abcdef"
	h := handler(path, store)
	header := challenge
	check := func(method, target, body string, code int, request string) {
		t.Helper()
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		if method == http.MethodGet && header != "" {
			r.Header.Set("X-Challenge", header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatal("unexpected status", w.Code)
		}
		if request == "" {
			if w.Body.Len() != 0 {
				t.Fatal("unexpected response body")
			}
			return
		}
		v, err := buildstatus.ParseReply(w.Body.Bytes(), request)
		if err != nil || v != (buildstatus.Record{Revision: "1a2b3c4d5e6f", Build: 1, Result: "passed"}) {
			t.Fatal("wrong build reply")
		}
	}
	check("GET", path, "", http.StatusNotFound, "")
	check("PUT", path+"?extra", record, http.StatusNotFound, "")
	check("POST", path, record, http.StatusMethodNotAllowed, "")
	for _, bad := range []string{record[:31], record + "x", strings.ToUpper(record)} {
		check("PUT", path, bad, http.StatusBadRequest, "")
	}
	check("PUT", path, record, http.StatusOK, record)
	h = handler(path, store)
	check("PUT", path, "0102"+record[4:], http.StatusConflict, "")
	check("GET", path, "", http.StatusOK, challenge)
	for _, header = range []string{"", challenge[1:], strings.ToUpper(challenge)} {
		check("GET", path, "", http.StatusBadRequest, "")
	}
	header = "f" + challenge[1:]
	check("GET", path, "", http.StatusOK, header)
}
