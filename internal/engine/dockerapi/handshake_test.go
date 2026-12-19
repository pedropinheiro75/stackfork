package dockerapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandshake(t *testing.T) {
	for _, method := range []string{"HEAD", "GET"} {
		w := httptest.NewRecorder()
		Handshake(w, httptest.NewRequest(method, "/_ping", nil))
		want := "OK"
		if method == "HEAD" {
			want = ""
		}
		if w.Code != 200 || w.Body.String() != want || w.Header().Get("API-Version") != "1.51" || w.Header().Get("OSType") != "linux" || w.Header().Get("Content-Length") != "2" {
			t.Fatal(w)
		}
	}
	for _, path := range []string{"/version", "/v1.51/version"} {
		w := httptest.NewRecorder()
		Handshake(w, httptest.NewRequest("GET", path, nil))
		var v struct {
			Version, ApiVersion, MinAPIVersion, Os, Arch string
			Platform                                     struct{ Name string }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != 200 || v.ApiVersion != "1.51" || v.MinAPIVersion != "1.51" || v.Os != "linux" || v.Arch != "arm64" || v.Platform.Name != "Stackfork" || v.Version != "0.0.0-experimental" {
			t.Fatal(v, err)
		}
	}
}

func TestRefusal(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		status       int
		change       func(*http.Request)
	}{
		{"GET", "/v1.51/containers/x/version", 501, nil},
		{"GET", "/v1.50/version", 400, nil}, {"GET", "/v1.52/version", 400, nil},
		{"POST", "/v1.51/containers/create", 501, nil}, {"DELETE", "/v1.51/containers/private", 501, nil},
		{"GET", "/v1.51/containers/json", 501, nil}, {"HEAD", "/version", 501, nil}, {"PUT", "/_ping", 501, nil},
		{"GET", "/version?private", 400, nil}, {"GET", "/version?", 400, nil}, {"GET", "/%76ersion", 400, nil},
		{"GET", "http://private/version", 400, nil}, {"GET", "//version", 501, nil},
		{"GET", "/_ping", 400, func(r *http.Request) { r.ContentLength = 1 }},
		{"GET", "/_ping", 400, func(r *http.Request) { r.TransferEncoding = []string{"chunked"} }},
		{"GET", "/_ping", 400, func(r *http.Request) { r.Header.Set("Upgrade", "private") }},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Authorization", "private")
		if tc.change != nil {
			tc.change(r)
		}
		w := httptest.NewRecorder()
		Handshake(w, r)
		var v map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || len(v) != 1 || v["message"] == "" || w.Code != tc.status || strings.Contains(w.Body.String(), "private") || w.Header().Get("API-Version") != "" {
			t.Fatalf("%s %s: %d %q", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}
