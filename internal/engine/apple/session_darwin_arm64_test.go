//go:build enginevm && enginecli

package apple

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

func TestReadSession(t *testing.T) {
	for _, p := range []struct {
		turn, prefer []string
		want         bool
	}{
		{[]string{"first"}, []string{"stackfork-reads-v1"}, true},
		{nil, []string{readPreference}, false},
		{[]string{"first"}, nil, false},
		{[]string{"first"}, []string{"other"}, false},
		{[]string{"first"}, []string{readPreference, readPreference}, false},
		{[]string{"first"}, []string{readPreference + ", other"}, false},
		{[]string{"warm"}, []string{readPreference}, false},
	} {
		if preferSession(&http.Request{Header: http.Header{"Prefer": p.prefer, "Stackfork-Read": p.turn}}) != p.want {
			t.Fatal("unexpected preference", p)
		}
	}
	// A delayed timer must not extend the offer.
	expired := readOffer{label: "warm", until: time.Now()}
	req := &http.Request{Method: "GET", Header: http.Header{"Stackfork-Read": {"warm"}}}
	if _, code, _ := expired.admit(req); code != 503 || expired.used.Load() {
		t.Fatal("expired offer was claimed")
	}
	for _, mode := range []string{"unused", "cutoff", "late", "slow", "failed", "stop", "exhausted"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testOffers(t, mode) })
		})
	}
}

func testOffers(t *testing.T, mode string) {
	r := probeReads{warm: true, readPath: "shared", addr: "host", tokens: [2]string{"first", "second"}, results: make(chan error, 1)}
	r.used[0].Store(true)
	r.session.Store(true)
	budget := 8 * time.Second
	switch mode {
	case "cutoff":
		budget = 4750 * time.Millisecond
	case "late":
		budget = 4 * time.Second
	}
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	done := make(chan struct{})
	result := make(chan error, 1)
	start := time.Now()
	go func() { result <- r.sessionReads(ctx, done, io.Discard) }()
	synctest.Wait()
	call := func(method string, turns ...string) (int, string) {
		req := &http.Request{Method: method, Host: r.addr, RequestURI: "/shared", Body: http.NoBody, Header: http.Header{"Stackfork-Read": turns}}
		_, code, label := r.admit(req)
		return code, label
	}
	check := func(method string, code int, label string, turns ...string) {
		t.Helper()
		if got, name := call(method, turns...); got != code || name != label {
			t.Fatalf("got %d %q, want %d %q", got, name, code, label)
		}
	}
	finish := func(after time.Duration, want error) {
		t.Helper()
		if err := <-result; err != want || time.Since(start) != after {
			t.Fatalf("got %v after %s, want %v after %s", err, time.Since(start), want, after)
		}
	}
	if mode == "late" {
		check("HEAD", 204, "busy")
		finish(time.Second, nil)
		return
	}
	check("HEAD", 204, "warm")
	if mode == "unused" || mode == "cutoff" {
		until := time.Second
		if mode == "cutoff" {
			until /= 2
		}
		time.Sleep(until - time.Nanosecond)
		check("HEAD", 204, "warm")
		time.Sleep(time.Nanosecond)
		check("GET", 503, "busy", "warm")
		check("HEAD", 204, "busy")
		finish(time.Second, nil)
		return
	}
	check("GET", 200, "warm", "warm")
	r.results <- nil
	synctest.Wait()
	check("GET", 409, "")
	check("GET", 409, "", "warm")
	check("GET", 409, "", "warm-2", "warm-2")
	check("HEAD", 204, "warm-2")
	time.Sleep(time.Second - time.Nanosecond)
	codes := make(chan int, 2)
	for range 2 {
		go func() { code, _ := call("GET", "warm-2"); codes <- code }()
	}
	a, b := <-codes, <-codes
	if !(a == 200 && b == 503 || b == 200 && a == 503) {
		t.Fatal("two contenders", a, b)
	}
	check("HEAD", 204, "busy")
	time.Sleep(time.Nanosecond)
	synctest.Wait()
	if len(result) > 0 {
		t.Fatal("abandoned a claimed read")
	}
	switch mode {
	case "stop":
		close(done)
		finish(time.Second, context.Canceled)
	case "failed":
		r.results <- io.ErrUnexpectedEOF
		finish(time.Second, io.ErrUnexpectedEOF)
	case "slow":
		time.Sleep(2800 * time.Millisecond)
		r.results <- nil
		synctest.Wait()
		check("HEAD", 204, "busy")
		finish(4800*time.Millisecond, nil)
	case "exhausted":
		for i := 3; i <= 31; i++ {
			r.results <- nil
			synctest.Wait()
			label := fmt.Sprintf("warm-%d", i)
			check("GET", 200, label, label)
		}
		r.results <- nil
		synctest.Wait()
		check("HEAD", 204, "busy")
		check("GET", 503, "busy", "warm-31")
		finish(2*time.Second, nil)
	}
}

func TestReadRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), probeLifetime)
		defer cancel()
		if !canRenew(ctx) {
			t.Fatal("lost the last full window")
		}
		time.Sleep(time.Nanosecond)
		if canRenew(ctx) || canRenew(context.Background()) {
			t.Fatal("unbounded or short renewal")
		}
	})
	req := func(label string, prefs ...string) *http.Request {
		h := http.Header{}
		if label != "" {
			h.Set("Stackfork-Read", label)
		}
		for _, pref := range prefs {
			h.Add("Prefer", pref)
		}
		return &http.Request{Host: "host", RequestURI: "/path", Body: http.NoBody, Method: "GET", Header: h}
	}
	if continuationChoice(req("next-4", continuationPreference), "next-5") != "" ||
		continuationChoice(req("first", finishPreference), "first") != "" ||
		continuationChoice(req("first", continuationPreference), "first") != continuationPreference {
		t.Fatal("unexpected first choice")
	}
	r := probeReads{generation: 5, addr: "host", readPath: "path", warm: true, tokens: [2]string{"one", "two"}}
	r.session.Store(true)
	for _, q := range []*http.Request{
		req("next-5"), req("next-5", ""), req("next-5", readPreference), req("next-4", finishPreference),
		req("next-5", continuationPreference, finishPreference), req("next-5", continuationPreference+", "+finishPreference),
		req("warm-4-1", continuationPreference), req("", continuationPreference),
	} {
		if i, status, _ := r.admit(q); i != -1 || status != 409 || r.used[0].Load() {
			t.Fatal("invalid renewal", q.Header)
		}
	}
	q := req("next-5", finishPreference)
	q.Header.Add("Stackfork-Read", "next-5")
	if _, code, _ := r.admit(q); code != 409 {
		t.Fatal("repeated label")
	}
	q = req("next-5", finishPreference)
	q.Method = "HEAD"
	if _, code, label := r.admit(q); code != 204 || label != "next-5" || r.used[0].Load() {
		t.Fatal("HEAD spent the turn")
	}
	results := make(chan int, 2)
	for _, pref := range []string{finishPreference, continuationPreference} {
		go func() { _, code, _ := r.admit(req("next-5", pref)); results <- code }()
	}
	a, b := <-results, <-results
	if !(a == 200 && b == 503 || a == 503 && b == 200) {
		t.Fatal("two decisions", a, b)
	}
}
