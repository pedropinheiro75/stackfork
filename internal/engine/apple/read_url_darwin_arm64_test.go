//go:build enginevm && enginecli

package apple

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Hold the turn fixed while the callers race. The optional timer uses
// the same claim as the second GET (see checkWarmAdmission).
func checkReadAdmission(t *testing.T) {
	r := probeReads{addr: "127.0.0.1:12345", readPath: "shared", warm: true, tokens: [2]string{"first", "second"}}
	req := &http.Request{Method: "GET", Host: r.addr, RequestURI: "/shared", Body: http.NoBody}
	for _, token := range r.tokens {
		req.RequestURI = "/" + token
		if r.claim(req) != -1 {
			t.Fatal("challenge accepted as path")
		}
	}
	req.RequestURI = "/shared"
	for i := range 2 {
		if i == 1 {
			r.warmReady.Store(true)
		}
		const n = 16
		start := make(chan struct{})
		results := make(chan int, n)
		for range n {
			go func() {
				<-start
				results <- r.claim(req)
			}()
		}
		close(start)
		count := 0
		for range n {
			if got := <-results; got != -1 {
				if got != i {
					t.Fatal("wrong turn", got)
				}
				count++
			}
		}
		if count != 1 {
			t.Fatal("admissions", count)
		}
	}
}

type trialReader struct {
	url, value string
	transport  *http.Transport
	seen       map[string]bool
}

func (r *trialReader) rejectOther(ctx context.Context, t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for _, kind := range []string{"host", "query", "body", "path"} {
		for _, method := range []string{"HEAD", "GET"} {
			res, err := r.request(ctx, t, method, kind)
			if err != nil {
				t.Fatal("invalid request transport", method, kind, err)
			}
			if data := readTrialBody(t, res); res.StatusCode != 404 || len(data) != 0 || len(res.Header.Values("Stackfork-Read")) != 0 {
				t.Fatal("unrelated request admitted", method, kind)
			}
		}
	}
}

func (r *trialReader) request(ctx context.Context, t *testing.T, method, kind string) (*http.Response, error) {
	t.Helper()
	var body io.Reader
	if kind == "body" {
		body = strings.NewReader("x")
	}
	req, err := http.NewRequestWithContext(ctx, method, r.url, body)
	if err != nil {
		t.Fatal("invalid read URL")
	}
	switch kind {
	case "host":
		req.Host = "other.invalid"
	case "query":
		req.URL.RawQuery = "other=1"
	case "path":
		req.URL.Path += "/"
	}
	return r.transport.RoundTrip(req)
}

func readTrialBody(t *testing.T, res *http.Response) []byte {
	t.Helper()
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 100))
	if err != nil || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("invalid read headers or body", err)
	}
	return data
}

// Observe only the trial's own listener and never replay a GET. During
// retirement the port may close a status connection before the next arm.
func (r *trialReader) wait(ctx context.Context, t *testing.T, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for {
		res, err := r.request(ctx, t, "HEAD", "")
		if err == nil {
			data := readTrialBody(t, res)
			if res.StatusCode != 204 || len(data) != 0 || len(res.Header.Values("Stackfork-Read")) != 1 {
				t.Fatal("invalid status response", res.StatusCode)
			}
			switch res.Header.Get("Stackfork-Read") {
			case want:
				return
			case "busy":
			default:
				t.Fatal("unexpected read offer while waiting for", want)
			}
		} else if want != "final" || !(errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)) {
			t.Fatal("status request failed", want, err)
		}
		select {
		case <-ctx.Done():
			t.Fatal("no read offer", want)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (r *trialReader) read(ctx context.Context, t *testing.T, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	res, err := r.request(ctx, t, "GET", "")
	if err != nil {
		t.Fatal("read request", want, err)
	}
	data := readTrialBody(t, res)
	if res.Header.Get("Stackfork-Read") != want || len(res.Header.Values("Stackfork-Read")) != 1 {
		t.Fatal("wrong turn, expected", want)
	}
	parts := strings.Split(string(data), ":")
	if res.StatusCode != 200 || len(parts) != 3 || parts[0] != "api" || parts[2] != r.value {
		t.Fatal("wrong read reply", res.StatusCode)
	}
	challenge := parts[1]
	if b, err := hex.DecodeString(challenge); err != nil || len(b) != 16 || strings.HasSuffix(r.url, "/"+challenge) || challenge == r.value || r.seen[challenge] {
		t.Fatal("invalid or repeated read challenge")
	}
	if r.seen == nil {
		r.seen = make(map[string]bool)
	}
	r.seen[challenge] = true
}
