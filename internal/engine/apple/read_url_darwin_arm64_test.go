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
		if _, code, _ := r.admit(req); code != 404 {
			t.Fatal("challenge accepted as path")
		}
	}
	req.RequestURI = "/shared"
	for i := range 2 {
		if i == 1 {
			r.warmReady.Store(true)
		}
		want := []string{"first", "warm"}[i]
		req.Header = http.Header{"Stackfork-Read": {want}}
		const n = 16
		start := make(chan struct{})
		results := make(chan int, n)
		for range n {
			go func() {
				<-start
				slot, code, turn := r.admit(req)
				if !(code == 200 && turn == want && slot == i || code == 503 && turn == "busy" && slot == -1) {
					t.Errorf("unexpected admission %d %d %q", slot, code, turn)
				}
				results <- slot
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
	check := func(method string, code int, turn string, fields ...string) {
		t.Helper()
		req.Method = method
		req.Header = http.Header{"Stackfork-Read": fields}
		slot, got, label := r.admit(req)
		if got != code || label != turn || code != 200 && slot != -1 {
			t.Fatalf("%s %q: slot %d status %d turn %q", method, fields, slot, got, label)
		}
	}
	check("HEAD", 204, "busy")
	check("GET", 503, "busy")
	// A fresh launch offers the final read on the very same URL.
	r = probeReads{addr: req.Host, readPath: "shared", tokens: [2]string{"", "last"}}
	for _, fields := range [][]string{{"warm"}, {"first"}, {""}, {"final", "final"}, {"final", "warm"}, {"final, warm"}} {
		check("GET", 409, "", fields...)
		check("HEAD", 204, "final")
	}
	check("GET", 200, "final")
	check("GET", 410, "", "final")
	check("HEAD", 410, "")
}

type trialReader struct {
	url, value string
	preference string
	session    bool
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

func (r *trialReader) request(ctx context.Context, t *testing.T, method, kind string, turns ...string) (*http.Response, error) {
	t.Helper()
	var body io.Reader
	if kind == "body" {
		body = strings.NewReader("x")
	}
	req, err := http.NewRequestWithContext(ctx, method, r.url, body)
	if err != nil {
		t.Fatal("invalid read URL")
	}
	for _, turn := range turns {
		req.Header.Add("Stackfork-Read", turn)
	}
	if r.preference != "" && method == "GET" {
		req.Header.Set("Prefer", r.preference)
	} else if r.session && method == "GET" && len(turns) == 1 && turns[0] == "first" {
		req.Header.Set("Prefer", "stackfork-reads-v1")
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
			case "warm-9":
				if !r.session || want != "final" {
					t.Fatal("unexpected unused turn")
				}
			default:
				t.Fatal("unexpected read offer while waiting for", want)
			}
		} else if want != "final" || !closedBetweenBoots(err) {
			t.Fatal("status request failed", want, err)
		}
		select {
		case <-ctx.Done():
			t.Fatal("no read offer", want)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// An EOF before the transport writes its HEAD can surface as an
// unexported net/http error, even with connection reuse disabled.
func closedBetweenBoots(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) ||
		err.Error() == "http: server closed idle connection"
}

func (r *trialReader) refuse(ctx context.Context, t *testing.T, code int, label string, turns ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	res, err := r.request(ctx, t, "GET", "", turns...)
	if err != nil {
		t.Fatal(err)
	}
	if data := readTrialBody(t, res); res.StatusCode != code || len(data) != 0 || res.Header.Get("Stackfork-Read") != label {
		t.Fatalf("unexpected read refusal %d %q", res.StatusCode, res.Header.Get("Stackfork-Read"))
	}
}

func (r *trialReader) read(ctx context.Context, t *testing.T, want string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	res, err := r.request(ctx, t, "GET", "", want)
	if err != nil {
		t.Fatal("read request", want, err)
	}
	data := readTrialBody(t, res)
	if res.Header.Get("Stackfork-Read") != want || len(res.Header.Values("Stackfork-Read")) != 1 {
		t.Fatal("wrong turn, expected", want)
	}
	applied := res.Header.Values("Preference-Applied")
	pref := r.preference
	if r.session && want == "first" {
		pref = "stackfork-reads-v1"
	}
	if pref != "" {
		if len(applied) != 1 || applied[0] != pref {
			t.Fatal("session not acknowledged")
		}
	} else if len(applied) != 0 {
		t.Fatal("unexpected session acknowledgement")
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
