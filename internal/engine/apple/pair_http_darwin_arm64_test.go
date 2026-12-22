//go:build enginevm && enginecli

package apple

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
)

type pairedRead struct {
	record      recovery.Record
	host, token string
	digest      [32]byte
	used        atomic.Bool
	visits      atomic.Uint32
	resume      func(context.Context) error
}

func (r *pairedRead) route() forward.Route {
	return forward.Route{Service: forward.Service{Project: r.record.Project, Slot: 1}, Generation: r.record.Generation}
}

func (r *pairedRead) valid(body []byte) bool {
	prefix := "api:" + r.token + ":"
	return len(body) == len(prefix)+32 && string(body[:len(prefix)]) == prefix && sha256.Sum256(body[len(prefix):]) == r.digest
}

// Only the exact, random request assigned to this hostname may use its
// one relay turn. The job receives a token and no HTTP request bytes.
func (r *pairedRead) handler(store *recovery.Store, call func(context.Context, relay.Route, []byte) ([]byte, error)) forward.Handler {
	live := func() bool {
		got, err := store.Load(r.record.Key)
		return err == nil && got == r.record && got.Phase == recovery.Ready
	}
	return func(ctx context.Context, route forward.Route, c net.Conn) {
		r.visits.Add(1)
		if route != r.route() || c.SetDeadline(time.Now().Add(5*time.Second)) != nil {
			return
		}
		req, err := http.ReadRequest(bufio.NewReader(io.LimitReader(c, 8192)))
		if err != nil {
			return
		}
		defer req.Body.Close()
		if req.Method != "GET" || req.Body != http.NoBody || req.Host != r.host || req.RequestURI != "/"+r.token {
			return
		}
		if r.resume == nil {
			if !live() || r.used.Swap(true) {
				return
			}
		} else if r.used.Swap(true) || r.resume(ctx) != nil || !live() {
			return
		}
		body, err := call(ctx, relayRoute(route), []byte(r.token))
		if err != nil || !r.valid(body) || !live() || ctx.Err() != nil {
			return
		}
		fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
	}
}

func checkPairHTTP(t *testing.T, ctx context.Context, phase string, link *relay.Projects, client *control.Client, owners probe.PairDisk, store *recovery.Store, pair *[2]preparedInput, ports [2]*forward.Port) {
	t.Helper()
	var reads [2]pairedRead
	var routes []proxy.Route
	var calls [2]pairedStream
	var idle [2]*pairedIdle
	target := probe.WakeTarget(phase)
	for i, item := range pair {
		var ready recovery.Record
		if target >= 0 {
			idle[i] = publishPair(t, store, item.launch, link)
			defer idle[i].gate.Interrupt()
			ready = idle[i].record
		} else {
			var err error
			ready, err = store.Update(item.launch, recovery.Ready)
			if err != nil {
				t.Fatal(err)
			}
		}
		r := &reads[i]
		r.host, r.record, r.digest = item.manifest.Hostname, ready, owners[i].Proof
		var token [16]byte
		rand.Read(token[:])
		r.token = hex.EncodeToString(token[:])
		if relayRoute(r.route()) != owners.Route(i) {
			t.Fatal("mismatched application route")
		}
		call := link.Call
		if target >= 0 {
			call = idle[i].read
		} else if phase != probe.PairHTTP && phase != probe.PairVerify {
			calls[i] = pairedStream{link: link, ready: make(chan struct{}), release: make(chan struct{})}
			call = calls[i].read
		}
		if err := ports[i].Activate(r.route(), r.handler(store, call)); err != nil {
			t.Fatal(err)
		}
		routes = append(routes, proxy.Route{Hostname: r.host, Target: ports[i].Address()})
	}
	l, err := proxy.ListenLoopback(0)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	addr := l.Addr().(*net.TCPAddr)
	if addr.IP.String() != "127.0.0.1" {
		t.Fatal("non-loopback proxy")
	}
	h, err := proxy.HostHandler(addr.Port, routes)
	if err != nil {
		t.Fatal(err)
	}
	server := http.Server{Handler: h, ReadHeaderTimeout: 2 * time.Second, IdleTimeout: 2 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(l) }()
	defer func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != http.ErrServerClosed {
			t.Error(err)
		}
	}()
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	type result struct {
		host   string
		status int
		body   []byte
		err    error
	}
	request := func(host string, r *pairedRead) <-chan result {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", "http://"+addr.String()+"/"+r.token, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		out := make(chan result, 1)
		go func() {
			res, err := transport.RoundTrip(req)
			if err != nil {
				out <- result{host: host, err: err}
				return
			}
			defer res.Body.Close()
			body, err := io.ReadAll(io.LimitReader(res.Body, relay.Limit+1))
			out <- result{host, res.StatusCode, body, err}
		}()
		return out
	}
	expect := func(out <-chan result, r *pairedRead, want int) {
		t.Helper()
		got := <-out
		if got.err != nil || got.status != want || want == 200 && !r.valid(got.body) {
			t.Fatal("wrong paired response", got.host, got.status, got.err)
		}
		if want != 200 {
			for _, token := range []string{r.token, reads[0].token, reads[1].token} {
				if strings.Contains(string(got.body), token) {
					t.Fatal("paired refusal exposed a token", got.host)
				}
			}
		}
	}
	expect(request("missing.localhost", &reads[0]), &reads[0], 404)
	for i := range reads {
		expect(request(reads[i].host, &reads[1-i]), &reads[1-i], 502)
	}
	for i := range reads {
		if reads[i].used.Load() {
			t.Fatal("wrong request used the relay")
		}
	}
	retire := func(i int) {
		t.Helper()
		r := &reads[i]
		stopped, err := store.Update(r.record, recovery.Stopped)
		if err != nil {
			t.Fatal(err)
		}
		pair[i].launch = stopped
		if err := ports[i].Retire(ctx, r.route()); err != nil {
			t.Fatal(err)
		}
		visits := r.visits.Load()
		expect(request(r.host, r), r, 502)
		if r.visits.Load() != visits {
			t.Fatal("retired port admitted another request")
		}
	}
	success := func(i int, out <-chan result) {
		t.Helper()
		r := &reads[i]
		expect(out, r, 200)
		if !r.used.Load() {
			t.Fatal("missing application read")
		}
		expect(request(r.host, r), r, 502)
		retire(i)
		t.Log("verified saved value and retired route", r.host)
	}
	if target >= 0 {
		checkPairWake(t, ctx, target, client, link, store, pair, ports, &reads, idle, func(host string, r *pairedRead) func(int) {
			t.Helper()
			out := request(host, r)
			return func(want int) { t.Helper(); expect(out, r, want) }
		})
		return
	}
	if phase == probe.PairHTTP || phase == probe.PairVerify {
		for i := range reads {
			success(i, request(reads[i].host, &reads[i]))
		}
		return
	}

	var pending [2]<-chan result
	for i := range reads {
		pending[i] = request(reads[i].host, &reads[i])
	}
	for i := range calls {
		select {
		case <-calls[i].ready:
		case got := <-pending[i]:
			t.Fatal("early paired response", i, got.status, got.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	status, err := client.Status(ctx)
	if err != nil || status.Running != 2 || status.MemoryBytes == 0 {
		t.Fatal("lost control during paired reads", status, err)
	}
	for i := range pending {
		select {
		case got := <-pending[i]:
			t.Fatal("unreleased paired response", i, got.status, got.err)
		default:
		}
	}
	withdraw := probe.Withdrawn(phase)
	if withdraw >= 0 {
		retire(withdraw)
		expect(pending[withdraw], &reads[withdraw], 502)
		t.Log("withdrew active read", reads[withdraw].host)
	}
	for i := range calls {
		if i != withdraw {
			close(calls[i].release)
		}
	}
	for i := range reads {
		if i != withdraw {
			success(i, pending[i])
		}
	}
}

// Each stream stays open after the guest acknowledges the application read.
// The host either retires its port or permits it to finish.
type pairedStream struct {
	link           *relay.Projects
	ready, release chan struct{}
}

func (p *pairedStream) read(ctx context.Context, route relay.Route, token []byte) ([]byte, error) {
	var body []byte
	err := p.link.Exchange(ctx, route, token, func(call context.Context, s *relay.Stream) error {
		if err := s.Send([]byte("read")); err != nil {
			return err
		}
		close(p.ready)
		select {
		case <-call.Done():
			return call.Err()
		case <-p.release:
		}
		if err := s.Finish(); err != nil {
			return err
		}
		return s.Receive(func(chunk []byte) error {
			if body != nil {
				return relay.ErrProtocol
			}
			body = chunk
			return nil
		})
	})
	return body, err
}

// A late valid reply must not outlive the launch that authorized it.
func checkPairedRead(t *testing.T) {
	for _, tc := range []string{"live", "wrong route", "wrong value", "before", "during", "old path", "wake denied", "wake pending"} {
		t.Run(tc, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Chmod(dir, 0700); err != nil {
				t.Fatal(err)
			}
			s, err := recovery.Open(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			record, err := s.Create(recovery.Key{Project: [32]byte{1}, Volume: 1})
			if err != nil {
				t.Fatal(err)
			}
			for _, phase := range []recovery.Phase{recovery.Starting, recovery.Ready} {
				record, err = s.Update(record, phase)
				if err != nil {
					t.Fatal(err)
				}
			}
			token, value := strings.Repeat("a", 32), strings.Repeat("b", 32)
			r := pairedRead{record: record, host: "main.localhost", token: token, digest: sha256.Sum256([]byte(value))}
			resumes := 0
			switch tc {
			case "old path", "wake denied", "wake pending":
				if _, err := s.Update(record, recovery.Sleeping); err != nil {
					t.Fatal(err)
				}
				r.record.Generation++
				r.resume = func(context.Context) error {
					resumes++
					if tc == "wake denied" {
						return recovery.ErrStale
					}
					// Success alone cannot publish a response without Ready.
					return nil
				}
			case "before":
				if _, err := s.Update(record, recovery.Stopped); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			handle := r.handler(s, func(_ context.Context, route relay.Route, p []byte) ([]byte, error) {
				calls++
				if route != relayRoute(r.route()) || string(p) != token {
					t.Error("crossed read")
				}
				if tc == "during" {
					if _, err := s.Update(record, recovery.Stopped); err != nil {
						t.Error(err)
					}
				}
				if tc == "wrong value" {
					value = token
				}
				return []byte("api:" + token + ":" + value), nil
			})
			a, b := net.Pipe()
			defer a.Close()
			if err := a.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			route := r.route()
			if tc == "wrong route" {
				route.Generation++
			}
			done := make(chan struct{})
			go func() {
				defer close(done)
				defer b.Close()
				handle(t.Context(), route, b)
			}()
			path := token
			if tc == "old path" {
				path = strings.Repeat("c", 32)
			}
			if _, err := fmt.Fprintf(a, "GET /%s HTTP/1.1\r\nHost: %s\r\n\r\n", path, r.host); err != nil && !(tc == "wrong route" && errors.Is(err, io.ErrClosedPipe)) {
				t.Fatal(err)
			}
			reply, err := io.ReadAll(a)
			<-done
			if err != nil {
				t.Fatal(err)
			}
			if tc == "live" {
				if !strings.HasPrefix(string(reply), "HTTP/1.1 200 OK") || !strings.HasSuffix(string(reply), "api:"+token+":"+value) {
					t.Fatal("missing valid response")
				}
			} else if len(reply) != 0 {
				t.Fatal("unexpected reply")
			}
			want := 1
			wantResume := 0
			switch tc {
			case "before", "wrong route", "old path":
				want = 0
			case "wake denied", "wake pending":
				want, wantResume = 0, 1
			}
			if resumes != wantResume {
				t.Fatal("unexpected wake attempts", resumes)
			}
			if calls != want {
				t.Fatal("unexpected relay calls", calls)
			}
		})
	}
}
