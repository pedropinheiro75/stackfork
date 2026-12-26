package dashboard

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

func TestIdleSharedWake(t *testing.T) {
	dir := t.TempDir()
	if err := (state.Idle{Minutes: 30, Containers: []string{"web"}}).Save(dir); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	g := &idleGateway{projects: new(sync.Map), transition: func(ctx context.Context, d string, action lifecycle.IdleAction, last time.Time) error {
		if action != lifecycle.IdleWake || d != dir {
			t.Error("wrong transition")
		}
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return (state.Idle{Minutes: 30}).Save(dir)
	}}
	tr := g.traffic("sf-test")
	if g.ready(t.Context(), tr, dir, false) == nil {
		t.Fatal("health probe woke a sleeper")
	}
	results := make(chan bool, 12)
	for range 12 {
		go func() { results <- g.ready(t.Context(), tr, dir, true) == nil }()
	}
	<-started
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if g.ready(ctx, tr, dir, true) == nil {
		t.Fatal("cancelled waiter succeeded")
	}
	close(release)
	for range 12 {
		if !<-results {
			t.Error("waiter failed")
		}
	}
	if calls.Load() != 1 {
		t.Errorf("woke %d times", calls.Load())
	}
}

func TestIdleWakeFailureAndRetry(t *testing.T) {
	dir := t.TempDir()
	if err := (state.Idle{Minutes: 1, Containers: []string{"a"}}).Save(dir); err != nil {
		t.Fatal(err)
	}
	g := &idleGateway{projects: new(sync.Map), transition: func(context.Context, string, lifecycle.IdleAction, time.Time) error { return errors.New("unavailable") }}
	tr := g.traffic("sf-test")
	if g.ready(t.Context(), tr, dir, true) == nil {
		t.Fatal("forwarded a failed wake")
	}
	p, err := state.ReadIdle(dir)
	if err != nil || !p.Sleeping() {
		t.Fatalf("lost sleep intent %v", err)
	}
	g.transition = func(context.Context, string, lifecycle.IdleAction, time.Time) error { return p.Awake(dir) }
	if g.ready(t.Context(), tr, dir, true) != nil {
		t.Fatal("retry failed")
	}
}

func idleHTTPGateway(t *testing.T, handler http.HandlerFunc) (*idleGateway, string, state.Manifest) {
	t.Helper()
	backend := httptest.NewServer(handler)
	t.Cleanup(backend.Close)
	u, _ := url.Parse(backend.URL)
	port, _ := strconv.Atoi(u.Port())
	base := t.TempDir()
	srv, err := New(base, t.TempDir(), "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	g := &idleGateway{projects: new(sync.Map), s: srv}
	const project = "sf-test"
	dir, err := state.Dir(base, project)
	if err != nil {
		t.Fatal(err)
	}
	m := state.Manifest{Root: t.TempDir(), Project: project, Hostname: "branch.localhost", WantRunning: true,
		Ports: []state.PortAlloc{{Service: "web", Target: 3000, Host: port}}}
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(`{"services":{"web":{"ports":[{"target":3000}]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	if err := (state.Idle{Minutes: 30}).Save(dir); err != nil {
		t.Fatal(err)
	}
	return g, dir, m
}

func TestIdleManualStartHint(t *testing.T) {
	g, dir, m := idleHTTPGateway(t, func(http.ResponseWriter, *http.Request) {
		t.Error("forwarded a refused request")
	})
	if err := (state.Idle{Minutes: 1, Containers: []string{"web"}}).Save(dir); err != nil {
		t.Fatal(err)
	}
	var wakes atomic.Int32
	for _, tc := range []struct {
		method, path string
		err          error
		manual       bool
	}{
		{"HEAD", "/health", lifecycle.ErrIdleChanged, false},
		{"GET", "/", errors.Join(lifecycle.ErrIdleChanged, errors.New("private detail")), true},
		{"POST", "/", lifecycle.ErrIdleChanged, true},
		{"GET", "/", errors.New(lifecycle.ErrIdleChanged.Error()), false},
		{"GET", "/", lifecycle.ErrIdleStopping, false},
	} {
		g.transition = func(context.Context, string, lifecycle.IdleAction, time.Time) error {
			wakes.Add(1)
			return tc.err
		}
		r := httptest.NewRequest(tc.method, "http://branch.localhost"+tc.path, nil)
		r.Header.Set("X-Stackfork-Project", m.Project)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		body, retry := w.Body.String(), w.Header().Get("Retry-After")
		if w.Code != http.StatusServiceUnavailable || strings.Contains(body, "private detail") {
			t.Fatalf("unsafe refusal: %d %q", w.Code, body)
		}
		if tc.manual {
			if retry != "" || !strings.Contains(body, "stackfork up") {
				t.Errorf("expected manual start for %s, got %q retry %q", tc.method, body, retry)
			}
		} else if retry != "5" || body != "Environment unavailable. Check Stackfork and try again.\n" {
			t.Errorf("unexpected retry advice for %s: %q retry %q", tc.method, body, retry)
		}
	}
	if wakes.Load() != 4 {
		t.Errorf("expected four wake attempts and a passive probe, got %d", wakes.Load())
	}
}

func TestIdleActivityAndRequestFidelity(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	g, dir, m := idleHTTPGateway(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Host != "branch.localhost" || r.Method != "POST" || r.URL.RequestURI() != "/job?id=7" || string(b) != "body" || r.Header.Get("X-Stackfork-Project") != "" {
			t.Error("request changed")
		}
		close(entered)
		<-release
		w.WriteHeader(http.StatusCreated)
	})
	project := m.Project
	tr := g.traffic(project)
	send := func(host string) int {
		r := httptest.NewRequest("POST", "http://"+host+"/job?id=7", strings.NewReader("body"))
		r.Header.Set("X-Stackfork-Project", project)
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w.Code
	}
	if send("other.localhost") != 404 {
		t.Fatal("allowed cross-project request")
	}
	done := make(chan int)
	go func() { done <- send(m.Hostname) }()
	select {
	case <-entered:
	case code := <-done:
		t.Fatalf("unexpected status %d", code)
	}
	tr.mu.Lock()
	if tr.active != 1 {
		t.Error("in-flight request unprotected")
	}
	tr.mu.Unlock()
	close(release)
	if <-done != 201 || tr.active != 0 || tr.last.IsZero() {
		t.Fatal("request completion not tracked")
	}
	m.WantRunning = false
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	if send(m.Hostname) != 404 {
		t.Fatal("manual stop ignored")
	}
	for _, path := range []string{"/health", "/HEALTHZ/?full=1", "/ready", "/%72eadyz/", "/livez", "/metrics", "/favicon.ico"} {
		for _, method := range []string{"GET", "HEAD", "POST"} {
			if meaningful(httptest.NewRequest(method, path, nil)) != (method == "POST") {
				t.Errorf("unexpected activity for %s %s", method, path)
			}
		}
	}
}

func TestIdleWebSocket(t *testing.T) {
	// Echo a single masked "ok" frame after the client checks the idle timer.
	nonce := base64.StdEncoding.EncodeToString([]byte("the sample nonce"))
	const accept = "s3pPLMBiTxaQ9kYGzzhZRbK+xOo="
	g, dir, m := idleHTTPGateway(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Sec-WebSocket-Key") != nonce || r.Header.Get("Upgrade") != "websocket" {
			http.Error(w, "missing handshake", http.StatusBadRequest)
			return
		}
		conn, buf, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(10 * time.Second))
		buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n")
		buf.Flush()
		var frame [8]byte
		if _, err := io.ReadFull(buf, frame[:]); err == nil {
			conn.Write([]byte{0x81, 2, frame[6] ^ frame[2], frame[7] ^ frame[3]})
		}
	})
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sleeper := state.Idle{Minutes: 1, Containers: []string{"web"}}
	check(sleeper.Save(dir))
	var wakes, stops atomic.Int32
	g.transition = func(_ context.Context, path string, action lifecycle.IdleAction, _ time.Time) error {
		switch action {
		case lifecycle.IdleWake:
			wakes.Add(1)
			return sleeper.Awake(path)
		case lifecycle.IdleSleep:
			stops.Add(1)
			return sleeper.Save(path)
		default:
			return errors.New("unexpected idle observation")
		}
	}
	g.probe = "test"
	done := make(chan struct{})
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.ServeHTTP(w, r)
		if r.Method == http.MethodGet {
			close(done)
		}
	}))
	defer gateway.Close()
	host := httptest.NewUnstartedServer(nil)
	defer host.Close()
	port := host.Listener.Addr().(*net.TCPAddr).Port
	route := proxy.Route{Hostname: m.Hostname, Target: gateway.Listener.Addr().String(), IdleProject: m.Project}
	handler, err := proxy.HostHandler(port, []proxy.Route{route})
	check(err)
	host.Config.Handler = handler
	host.Start()
	check(proxy.WritePort(g.s.NewStateBase, port))

	// RFC 6455 section 1.3 handshake, with a deadline covering the frame too.
	socket, err := net.DialTimeout("tcp", host.Listener.Addr().String(), 5*time.Second)
	check(err)
	defer socket.Close()
	check(socket.SetDeadline(time.Now().Add(10 * time.Second)))
	_, err = io.WriteString(socket, "GET /hmr HTTP/1.1\r\nHost: "+m.Hostname+"\r\n"+
		"Connection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n"+
		"Sec-WebSocket-Key: "+nonce+"\r\n\r\n")
	check(err)
	reader := bufio.NewReader(socket)
	resp, err := http.ReadResponse(reader, nil)
	check(err)
	defer resp.Body.Close()
	if resp.StatusCode != 101 || resp.Header.Get("Sec-WebSocket-Accept") != accept || wakes.Load() != 1 {
		t.Fatalf("upgrade returned %d after %d wakes", resp.StatusCode, wakes.Load())
	}

	tr := g.traffic(m.Project)
	age := func() {
		tr.mu.Lock()
		tr.last = time.Now().Add(-2 * time.Minute)
		tr.mu.Unlock()
	}
	tick := func(want int32) {
		t.Helper()
		g.tick()
		tr.mu.Lock()
		f := tr.flight
		tr.mu.Unlock()
		if f != nil {
			<-f.done
			check(f.err)
		}
		if stops.Load() != want {
			t.Fatalf("got %d stops, want %d", stops.Load(), want)
		}
	}
	age()
	tick(0) // The open connection alone protects the branch.
	_, err = socket.Write([]byte{0x81, 0x82, 1, 2, 3, 4, 'o' ^ 1, 'k' ^ 2})
	check(err)
	var reply [4]byte
	_, err = io.ReadFull(reader, reply[:])
	check(err)
	if string(reply[:]) != "\x81\x02ok" {
		t.Fatalf("unexpected reply %x", reply)
	}
	check(socket.Close())
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("gateway still holds the closed socket")
	}
	tick(0) // Closing the connection starts a fresh quiet interval.
	age()
	tick(1)
}

func TestIdleWriteDuringWake(t *testing.T) {
	for _, tc := range []struct {
		name string
		want int
	}{
		{"created", http.StatusCreated},
		{"lost reply", http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes, wakes atomic.Int32
			g, dir, m := idleHTTPGateway(t, func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != "POST" || r.URL.RequestURI() != "/job?id=7" || string(body) != "survivor" {
					t.Errorf("unexpected write: %s %s %q (%v)", r.Method, r.URL, body, err)
				}
				writes.Add(1)
				if tc.want == http.StatusBadGateway {
					panic(http.ErrAbortHandler) // The app saved the write but sent no reply.
				}
				w.WriteHeader(http.StatusCreated)
			})
			p := state.Idle{Minutes: 30, Containers: []string{"web"}}
			if err := p.Save(dir); err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			started, release := make(chan struct{}), make(chan struct{})
			g.transition = func(wake context.Context, target string, action lifecycle.IdleAction, _ time.Time) error {
				if wakes.Add(1) != 1 || action != lifecycle.IdleWake || target != dir {
					return errors.New("unexpected transition")
				}
				close(started)
				select {
				case <-release:
					if err := wake.Err(); err != nil {
						t.Errorf("wake cancelled before dispatch: %v", err)
						return err
					}
					return p.Awake(dir)
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			tr := g.traffic(m.Project)
			var wg sync.WaitGroup
			defer func() {
				stop()
				wg.Wait()
				tr.mu.Lock()
				f := tr.flight
				tr.mu.Unlock()
				if f != nil {
					<-f.done
				}
			}()
			post := func(client context.Context, body string) <-chan int {
				r := httptest.NewRequestWithContext(client, "POST", "http://"+m.Hostname+"/job?id=7", strings.NewReader(body))
				r.Header.Set("X-Stackfork-Project", m.Project)
				done := make(chan int, 1)
				wg.Go(func() {
					w := httptest.NewRecorder()
					g.ServeHTTP(w, r)
					done <- w.Code
				})
				return done
			}
			first, cancel := context.WithCancel(ctx)
			defer cancel()
			left := post(first, "cancelled")
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("first POST did not start a wake")
			}
			last := post(ctx, "survivor")
			for {
				tr.mu.Lock()
				active := tr.active
				tr.mu.Unlock()
				if active == 2 {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatal("second POST did not join the wake")
				case <-time.After(time.Millisecond):
				}
			}
			// Cancel only after both handlers are active. A disconnected
			// socket need not cancel its handler this early.
			cancel()
			select {
			case code := <-left:
				if code != http.StatusServiceUnavailable {
					t.Fatalf("cancelled handler returned %d", code)
				}
			case <-ctx.Done():
				t.Fatal("cancelled request waited for wake")
			}
			if writes.Load() != 0 {
				t.Fatal("forwarded a write before readiness")
			}
			close(release)
			if got := <-last; got != tc.want || writes.Load() != 1 || wakes.Load() != 1 {
				t.Fatalf("status %d, writes %d, wakes %d", got, writes.Load(), wakes.Load())
			}
		})
	}
}

func TestIdleCardAndResume(t *testing.T) {
	in := decided(inventory.Instance{Project: "sf-sleep", App: "Store", Branch: "feature", State: inventory.StateStopped, WantRunning: true, Sleeping: true, IdleMinutes: 30, Memory: "0 MiB", WakeURL: "http://feature.localhost"})
	if len(resumable([]inventory.Instance{in})) != 0 {
		t.Fatal("resumed sleeper")
	}
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "project", buildProjects([]inventory.Instance{in})[0]); err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"Sleeping", "RAM 0 MiB", "Sleep · 30 min", "Wake</a>", "Stop and disable wake"} {
		if !strings.Contains(b.String(), part) {
			t.Errorf("missing %s", part)
		}
	}
}

func TestIdlePendingRecoveryMenu(t *testing.T) {
	for _, status := range []string{inventory.StateStopped, inventory.StatePartial} {
		in := decided(inventory.Instance{Project: "sf-pending", App: "Store", Branch: "feature", State: status, WantRunning: true, IdlePending: true, IdleMinutes: 30})
		if len(resumable([]inventory.Instance{in})) != 0 {
			t.Fatal("resumed a pending branch")
		}
		var b bytes.Buffer
		if err := indexTemplate.ExecuteTemplate(&b, "project", buildProjects([]inventory.Instance{in})[0]); err != nil {
			t.Fatal(err)
		}
		if strings.Count(b.String(), `data-action="up"`) != 1 || !strings.Contains(b.String(), "Start manually") || strings.Contains(b.String(), "Pin to keep awake") {
			t.Fatal("missing or duplicate recovery action", status)
		}
	}
}

func TestIdleTransitionWarnings(t *testing.T) {
	s := resourcesServer(t)
	defer s.Close()
	instances := s.cache.last.Instances
	for i := range instances {
		instances[i].IdleMinutes = 30
		instances[i].WantRunning = true
	}
	original := []string{"existing", "untouched"}
	instances[0].Warnings = original[:1]
	dir := t.TempDir()
	instances[0].Project = filepath.Base(dir)
	g := &idleGateway{projects: new(sync.Map), s: s}
	tr := g.traffic(instances[0].Project)
	attempt := func(action lifecycle.IdleAction, failure error, want string) {
		t.Helper()
		g.transition = func(context.Context, string, lifecycle.IdleAction, time.Time) error { return failure }
		tr.mu.Lock()
		f := g.begin(tr, dir, action)
		tr.mu.Unlock()
		<-f.done
		if f.err != failure {
			t.Fatalf("transition returned %v, want %v", f.err, failure)
		}
		inv, err := s.cardInventory()
		if err != nil {
			t.Fatal(err)
		}
		got := inv.Instances[0].Warnings
		if len(got) == 0 || got[0] != "existing" || original[1] != "untouched" || len(inv.Instances[1].Warnings) != 0 {
			t.Fatal("changed cached or unrelated warnings", got)
		}
		if want == "" {
			if len(got) != 1 {
				t.Fatal("obsolete failure", got)
			}
		} else if len(got) != 2 || !strings.Contains(got[1], want) || strings.Contains(got[1], "private") {
			t.Fatal("missing or unsafe warning", got)
		}
	}
	failure := errors.New("private docker output")
	// Compose can report an error before the watcher knows whether the
	// services stopped. Keep the warning until the outcome is known.
	for _, asleep := range []bool{true, false} {
		p := state.Idle{Minutes: 30, Containers: []string{"web"}, Pending: true, PendingTarget: "exited"}
		if err := p.Save(dir); err != nil {
			t.Fatal(err)
		}
		instances[0].Sleeping = false
		instances[0].IdlePending = true
		attempt(lifecycle.IdleSleep, failure, "sleep failed")
		attempt(lifecycle.IdleObserve, nil, "sleep failed")
		p.Pending = false
		if !asleep {
			p.Containers = nil
		}
		if err := p.Save(dir); err != nil {
			t.Fatal(err)
		}
		instances[0].IdlePending = false
		instances[0].Sleeping = asleep
		attempt(lifecycle.IdleObserve, nil, "")
	}
	attempt(lifecycle.IdleSleep, state.ErrLocked, "")
	attempt(lifecycle.IdleSleep, failure, "sleep failed")
	attempt(lifecycle.IdleSleep, nil, "sleep failed") // skipped while busy
	if err := (state.Idle{Minutes: 30, Containers: []string{"web"}}).Save(dir); err != nil {
		t.Fatal(err)
	}
	// A failed command can still leave a confirmed sleep. The error
	// reaches the caller, but even a cached card should lose its warning.
	attempt(lifecycle.IdleSleep, failure, "")
	instances[0].Sleeping = true
	attempt(lifecycle.IdleSleep, failure, "")
	attempt(lifecycle.IdleSleep, nil, "")
	attempt(lifecycle.IdleWake, failure, "wake failed")
	attempt(lifecycle.IdleSleep, failure, "wake failed")
	attempt(lifecycle.IdleObserve, nil, "wake failed")
	attempt(lifecycle.IdleObserve, failure, "wake failed")
	instances[0].Sleeping = false
	// Manual up can clear the reservation without rewriting the manifest.
	if p, w := s.idleProblem(&instances[0]); p != "" || w != "" {
		t.Fatal("stale warning after manual up")
	}
	if err := (state.Idle{Minutes: 30}).Save(dir); err != nil {
		t.Fatal(err)
	}
	// A manual start cleared the reservation without rewriting the
	// manifest. A later successful sleep must retire the old wake error.
	if err := (state.Idle{Minutes: 30, Containers: []string{"web"}}).Save(dir); err != nil {
		t.Fatal(err)
	}
	instances[0].Sleeping = true
	attempt(lifecycle.IdleSleep, nil, "")
	instances[0].Sleeping = false
	if err := (state.Idle{Minutes: 30}).Save(dir); err != nil {
		t.Fatal(err)
	}
	attempt(lifecycle.IdleObserve, nil, "")
	instances[0].IdlePending = true
	attempt(lifecycle.IdleWake, lifecycle.ErrIdleStopping, "")
	attempt(lifecycle.IdleObserve, failure, "confirm the service state")
	attempt(lifecycle.IdleObserve, nil, "")
	attempt(lifecycle.IdleWake, failure, "wake failed")
	instances[0].Used = time.Now().Add(time.Minute)
	if p, w := s.idleProblem(&instances[0]); p != "" || w != "" {
		t.Fatal("stale warning after a manual change")
	}
	instances[0].Used = time.Time{}
	attempt(lifecycle.IdleWake, nil, "")
	if err := os.WriteFile(filepath.Join(dir, "idle.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	attempt(lifecycle.IdleSleep, failure, "sleep failed")
	instances[0].IdleMinutes = 0
	attempt(lifecycle.IdleSleep, failure, "")
}

func TestIdleGatewayBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, delay := range []time.Duration{59 * time.Second, 76 * time.Second} {
			g := &idleGateway{projects: new(sync.Map), transition: func(ctx context.Context, _ string, _ lifecycle.IdleAction, _ time.Time) error {
				select {
				case <-time.After(delay):
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}}
			tr := g.traffic("sf-test")
			start := time.Now()
			tr.mu.Lock()
			f := g.begin(tr, "sf-test", lifecycle.IdleWake)
			tr.mu.Unlock()
			<-f.done
			if delay < 75*time.Second {
				if f.err != nil || time.Since(start) != delay {
					t.Fatal("slow wake cut short", f.err)
				}
			} else if f.err != context.DeadlineExceeded || time.Since(start) != 75*time.Second {
				t.Fatal("gateway deadline", time.Since(start), f.err)
			}
		}
	})
}

func TestIdleLongStopDuringVisit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := t.TempDir()
		p := state.Idle{Minutes: 1, Containers: []string{"web"}, Pending: true, PendingTarget: "exited"}
		if err := p.Save(dir); err != nil {
			t.Fatal(err)
		}
		var wakes atomic.Int32
		g := &idleGateway{projects: new(sync.Map)}
		g.transition = func(ctx context.Context, _ string, action lifecycle.IdleAction, _ time.Time) error {
			if action == lifecycle.IdleWake {
				wakes.Add(1)
				return p.Awake(dir)
			}
			if limit, ok := ctx.Deadline(); !ok || time.Until(limit) != 15*time.Minute {
				t.Error("missing outer sleep limit")
			}
			select {
			case <-time.After(95 * time.Second):
				p.Pending = false
				return p.Save(dir)
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		tr := g.traffic("sf-test")
		start := time.Now()
		tr.mu.Lock()
		f := g.begin(tr, dir, lifecycle.IdleSleep)
		tr.mu.Unlock()
		// The visit has its own deadline. It cannot abort the stop or
		// trigger a start once it has left.
		if g.ready(t.Context(), tr, dir, true) == nil || time.Since(start) != 90*time.Second {
			t.Fatal("visit did not time out independently", time.Since(start))
		}
		<-f.done
		if f.err != nil || time.Since(start) != 95*time.Second || wakes.Load() != 0 {
			t.Fatal("stop interrupted or stale visit started a wake", f.err, wakes.Load())
		}
		expired, cancel := context.WithCancel(t.Context())
		cancel()
		if g.ready(expired, tr, dir, true) == nil {
			t.Fatal("accepted an expired visit")
		}
		synctest.Wait()
		if wakes.Load() != 0 {
			t.Fatal("expired visit started the branch")
		}
		if g.ready(t.Context(), tr, dir, true) != nil || wakes.Load() != 1 {
			t.Fatal("new visit failed to wake the branch")
		}
	})
}

func TestIdleGatewayTakeover(t *testing.T) {
	base := t.TempDir()
	s := &Server{NewStateBase: base, LegacyStateBase: t.TempDir()}
	lock, err := state.AcquireLock(filepath.Join(base, "watch.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	if err := state.WritePrivate(filepath.Join(base, "idle-port"), 51112); err != nil {
		t.Fatal(err)
	}
	if lifecycle.GatewayPort(base) != 0 {
		t.Fatal("old port became live before binding")
	}
	// Leave the watcher running but make registration fail after bind.
	blocked := filepath.Join(base, "idle-gateway.lock")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	if g := s.startIdleGateway(new(sync.Map)); g != nil {
		g.close()
		t.Fatal("unexpected registration")
	}
	if lifecycle.GatewayPort(base) != 0 {
		t.Fatal("failed listener advertised")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	g := s.startIdleGateway(new(sync.Map))
	if g == nil {
		t.Fatal("gateway did not recover")
	}
	if lifecycle.GatewayPort(base) == 0 {
		t.Error("missing live gateway")
	}
	g.close()
	if lifecycle.GatewayPort(base) != 0 || state.Held(blocked) {
		t.Fatal("closed gateway still registered")
	}
}

// Lose the HTTP server without closing the watcher. A failed replacement
// must not forget an active request or start a second wake for that branch.
func TestIdleGatewayReplacement(t *testing.T) {
	base := t.TempDir()
	s, err := New(base, t.TempDir(), "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	lock, err := state.AcquireLock(filepath.Join(base, "watch.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Release()
	var projects sync.Map
	poll := func(g *idleGateway) *idleGateway { return s.ensureIdleGateway(g, &projects, false) }
	first := poll(nil)
	if first == nil {
		t.Fatal("missing first gateway")
	}
	defer first.close()
	if other := poll(first); other != first {
		if other != nil {
			other.close()
		}
		t.Fatal("replaced a running listener")
	}
	dir, err := state.Dir(base, "sf-test")
	if err != nil {
		t.Fatal(err)
	}
	sleeping := state.Idle{Minutes: 30, Containers: []string{"web"}}
	if err := sleeping.Save(dir); err != nil {
		t.Fatal(err)
	}
	tr := first.traffic("sf-test")
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	first.transition = func(context.Context, string, lifecycle.IdleAction, time.Time) error {
		close(entered)
		<-release
		return sleeping.Awake(dir)
	}
	tr.mu.Lock()
	tr.active++
	flight := first.begin(tr, dir, lifecycle.IdleWake)
	tr.mu.Unlock()
	<-entered
	defer func() { unblock(); <-flight.done }()
	first.server.Close()
	select {
	case <-first.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("registration still held")
	}
	if lifecycle.GatewayPort(base) != 0 {
		t.Fatal("dead gateway advertised")
	}
	blocked := filepath.Join(base, "idle-gateway.lock")
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	failed := poll(first)
	if failed != nil {
		failed.close()
		t.Fatal("failed registration still active")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	next := poll(failed)
	if next == nil {
		t.Fatal("watcher did not retry")
	}
	defer next.close()
	if next.probe == first.probe || lifecycle.GatewayPort(base) == 0 {
		t.Fatal("no fresh registration")
	}
	if next.traffic("sf-test") != tr {
		t.Fatal("lost project traffic")
	}
	tr.mu.Lock()
	same := tr.active == 1 && tr.flight == flight
	tr.active--
	tr.mu.Unlock()
	if !same {
		t.Fatal("lost activity or transition")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if next.ready(ctx, tr, dir, true) == nil {
		t.Fatal("joined a pending wake after cancellation")
	}
	unblock()
	<-flight.done
	if flight.err != nil || next.ready(t.Context(), tr, dir, true) != nil {
		t.Fatal("lost completed wake")
	}
	s.Close()
	next.close()
	select {
	case <-next.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("gateway did not exit")
	}
	if late := poll(next); late != nil {
		late.close()
		t.Fatal("restarted after shutdown")
	}
	if lifecycle.GatewayPort(base) != 0 {
		t.Fatal("gateway left registered")
	}
}

func TestIdleProbeClosesConnection(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply string
		want  bool
	}{
		{"current", "current", true},
		{"stale", "old", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			closed := make(chan struct{}, 1)
			router := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "HEAD" || r.Host != "app.localhost" || r.Header.Get("X-Stackfork-Probe") != "current" {
					t.Error("unexpected route probe")
				}
				if r.Close {
					t.Error("probe asked the proxy to close first")
				}
				w.Header().Set("X-Stackfork-Probe", tc.reply)
				w.WriteHeader(http.StatusNoContent)
			}))
			router.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateClosed {
					closed <- struct{}{}
				}
			}
			router.Start()
			defer router.Close()
			if err := proxy.WritePort(base, router.Listener.Addr().(*net.TCPAddr).Port); err != nil {
				t.Fatal(err)
			}
			g := idleGateway{s: &Server{NewStateBase: base}, probe: "current"}
			if g.routed("app.localhost") != tc.want {
				t.Fatal("wrong route result")
			}
			select {
			case <-closed:
			case <-time.After(2 * time.Second):
				t.Fatal("dashboard kept the route probe open")
			}
		})
	}
}

// While registration is down the proxy can serve an app directly.
// The old listener's last request no longer proves how long it was quiet.
func TestIdleAfterDirectRoute(t *testing.T) {
	base := t.TempDir()
	s, err := New(base, t.TempDir(), "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := state.Manifest{Project: "sf-test", Hostname: "branch.localhost", WantRunning: true}
	dir, err := state.Dir(base, m.Project)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	if err := (state.Idle{Minutes: 1}).Save(dir); err != nil {
		t.Fatal(err)
	}
	var probes atomic.Int32
	var direct atomic.Bool
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if direct.Load() && r.Host == m.Hostname && r.Method == "GET" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Host != m.Hostname || r.Method != "HEAD" || r.Header.Get("X-Stackfork-Probe") != "new" {
			t.Error("unexpected probe")
		}
		probes.Add(1)
		if direct.Load() {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("X-Stackfork-Probe", "new")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer router.Close()
	u, _ := url.Parse(router.URL)
	port, _ := strconv.Atoi(u.Port())
	if err := proxy.WritePort(base, port); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	old := now.Add(-2 * time.Minute)
	tick := func(g *idleGateway, tr *traffic) {
		g.tick()
		tr.mu.Lock()
		f := tr.flight
		tr.mu.Unlock()
		if f != nil {
			<-f.done
		}
	}
	t.Run("route restored", func(t *testing.T) {
		direct.Store(true)
		defer direct.Store(false)
		g := &idleGateway{s: s, projects: new(sync.Map), started: old, probe: "new"}
		var stops atomic.Int32
		g.transition = func(_ context.Context, got string, action lifecycle.IdleAction, last time.Time) error {
			if got != dir || action != lifecycle.IdleSleep {
				t.Error("unexpected transition")
			}
			stops.Add(1)
			return nil
		}
		tr := g.traffic(m.Project)
		tick(g, tr)
		tick(g, tr)
		if probes.Load() != 2 || stops.Load() != 0 {
			t.Fatal("failed probes must keep the project awake and retry")
		}
		req, err := http.NewRequest("GET", router.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = m.Hostname
		res, err := router.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatal("direct request failed")
		}
		direct.Store(false)
		gapEnd := time.Now()
		tick(g, tr)
		if probes.Load() != 3 || stops.Load() != 0 || tr.last.Before(gapEnd) {
			t.Fatal("no fresh quiet interval on route return")
		}
		tick(g, tr)
		if probes.Load() != 3 || stops.Load() != 0 {
			t.Fatal("checked too soon after route return")
		}
		// Advance the age of the same record, leaving the listener up.
		tr.last = tr.last.Add(-time.Minute)
		tick(g, tr)
		if probes.Load() != 4 || stops.Load() != 1 {
			t.Fatal("missed sleep after route recovery")
		}
	})
	for _, tc := range []struct {
		name          string
		started, last time.Time
		wantSleep     bool
	}{
		{"replaced", now, old, false},
		{"recent request", old, now, false},
		{"quiet again", old, old, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probes.Store(0)
			requested := make(chan time.Time, 1)
			g := &idleGateway{s: s, projects: new(sync.Map), started: tc.started, probe: "new"}
			g.transition = func(_ context.Context, got string, action lifecycle.IdleAction, last time.Time) error {
				if got != dir || action != lifecycle.IdleSleep {
					t.Error("unexpected transition")
				}
				requested <- last
				return nil
			}
			tr := g.traffic(m.Project)
			tr.last = tc.last
			tick(g, tr)
			if !tc.wantSleep {
				if probes.Load() != 0 || len(requested) != 0 {
					t.Fatal("considered sleep before a full quiet interval")
				}
			} else if probes.Load() != 1 || len(requested) != 1 || <-requested != old {
				t.Fatal("missed sleep after a full quiet interval")
			}
		})
	}
}

// A direct host route can serve requests before that branch's first
// idle probe. A sibling still using the gateway keeps its own clock.
func TestIdleDirectSiblings(t *testing.T) {
	t.Run("before threshold", func(t *testing.T) { checkDirectSiblings(t, false) })
	t.Run("during lease", func(t *testing.T) { checkDirectSiblings(t, true) })
}

func checkDirectSiblings(t *testing.T, leased bool) {
	base := t.TempDir()
	s, err := New(base, t.TempDir(), "test", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var restored, protected atomic.Bool
	router := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if protected.Load() && r.Host == "b.localhost" && r.Method == "HEAD" {
			t.Error("probed a branch during its lease")
		}
		if !restored.Load() && r.Host != "c.localhost" {
			if r.Method != "GET" {
				t.Error("probed a known direct service", r.Host)
			}
			w.WriteHeader(200)
			return
		}
		if r.Method != "HEAD" || r.Header.Get("X-Stackfork-Probe") != "new" {
			t.Error("unexpected gateway request", r.Host)
		}
		w.Header().Set("X-Stackfork-Probe", "new")
		w.WriteHeader(204)
	}))
	defer router.Close()
	u, _ := url.Parse(router.URL)
	port, _ := strconv.Atoi(u.Port())
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(proxy.WritePort(base, port))
	dir := proxy.Dir(base)
	lock, err := state.AcquireLock(filepath.Join(dir, "host.lock"))
	check(err)
	defer lock.Release()

	old := time.Now().Add(-2 * time.Minute)
	g := &idleGateway{s: s, projects: new(sync.Map), started: old, probe: "new"}
	var routes []proxy.Route
	for _, name := range []string{"a", "b", "c"} {
		m := state.Manifest{Project: "sf-" + name, Hostname: name + ".localhost", WantRunning: true}
		instance, err := state.Dir(base, m.Project)
		check(err)
		check(state.WritePrivate(filepath.Join(instance, "manifest.json"), m))
		check((state.Idle{Minutes: 1}).Save(instance))
		routes = append(routes, proxy.Route{Hostname: m.Hostname, Target: "127.0.0.1:21111", IdleProject: m.Project})
	}
	publish := func(generation string, table []proxy.Route) {
		check(state.WritePrivate(filepath.Join(dir, "host.json"), map[string]any{
			"Port": port, "Generation": generation, "Routes": table,
		}))
		check(state.WritePrivate(filepath.Join(dir, "host-ready"), generation))
	}
	direct := append([]proxy.Route(nil), routes...)
	for i := range 2 {
		direct[i].IdleProject = ""
		direct[i].Target = "127.0.0.1:" + strconv.Itoa(22001+i)
	}
	publish("direct", direct)
	stops := make(chan string, 3)
	g.transition = func(_ context.Context, dir string, action lifecycle.IdleAction, _ time.Time) error {
		if action != lifecycle.IdleSleep {
			t.Error("unexpected wake")
		}
		stops <- filepath.Base(dir)
		return (state.Idle{Minutes: 1, Containers: []string{"web"}}).Save(dir)
	}
	tick := func() {
		g.tick()
		for _, route := range routes {
			tr := g.traffic(route.IdleProject)
			tr.mu.Lock()
			f := tr.flight
			tr.mu.Unlock()
			if f != nil {
				<-f.done
				check(f.err)
			}
		}
	}
	a, b := g.traffic("sf-a"), g.traffic("sf-b")
	lease := func(until time.Time) {
		instance, err := state.Dir(base, "sf-b")
		check(err)
		check((state.Idle{Minutes: 1, Until: until.Unix()}).Save(instance))
	}
	if leased {
		protected.Store(true)
		lease(time.Now().Add(time.Hour))
	} else {
		b.last = time.Now()
	}
	tick()
	if len(stops) != 1 || <-stops != "sf-c" {
		t.Fatal("healthy route did not sleep independently")
	}
	for _, route := range direct[:2] {
		req, err := http.NewRequest("GET", router.URL, nil)
		check(err)
		req.Host = route.Hostname
		resp, err := router.Client().Do(req)
		check(err)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatal("direct request failed", route.Hostname)
		}
	}

	restored.Store(true)
	// Another direct host must not trigger probes on a protected branch.
	other := proxy.Route{Hostname: "other.localhost", Target: "127.0.0.1:22111"}
	publish("restored", append(routes, other))
	restoredAt := time.Now()
	if leased {
		tick()
		if len(stops) != 0 {
			t.Fatal("stopped a branch during its lease")
		}
		protected.Store(false)
		// Simulate expiry without a request through the restored gateway.
		lease(time.Now().Add(-time.Second))
	}
	start := time.Now()
	tick()
	if len(stops) != 0 || a.last.Before(restoredAt) || b.last.Before(start) {
		t.Fatal("both branches need a new quiet interval on route return")
	}
	tick()
	if len(stops) != 0 {
		t.Fatal("slept before a full interval")
	}
	a.last = a.last.Add(-time.Minute)
	b.last = b.last.Add(-time.Minute)
	tick()
	if len(stops) != 2 || <-stops == <-stops {
		t.Fatal("both branches should sleep after the interval")
	}
}

func TestIdlePendingObservation(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s := &Server{NewStateBase: t.TempDir(), LegacyStateBase: t.TempDir()}
			dir, err := state.Dir(s.NewStateBase, "sf-pending")
			if err != nil {
				t.Fatal(err)
			}
			if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), state.Manifest{Project: "sf-pending", WantRunning: true}); err != nil {
				t.Fatal(err)
			}
			p := state.Idle{Minutes: 30, Pending: true, Containers: []string{"web", "db"}}
			if err := p.Save(dir); err != nil {
				t.Fatal(err)
			}
			g := &idleGateway{s: s, projects: new(sync.Map), started: time.Now()}
			tr := g.traffic("sf-pending")
			release := make(chan struct{})
			var checks, wakes atomic.Int32
			g.transition = func(ctx context.Context, got string, action lifecycle.IdleAction, _ time.Time) error {
				if got != dir {
					t.Error("checked another branch")
				}
				switch action {
				case lifecycle.IdleObserve:
					checks.Add(1)
					if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) != 10*time.Second {
						t.Error("observation could consume the wake budget")
					}
					select {
					case <-release:
					case <-ctx.Done():
						t.Error("unexpected timeout")
						return ctx.Err()
					}
					if mixed {
						return errors.New("partial start")
					}
				case lifecycle.IdleWake:
					wakes.Add(1)
				default:
					t.Error("attempted another stop")
				}
				return p.Awake(dir)
			}
			tr.active++
			g.tick()
			synctest.Wait()
			if checks.Load() != 0 {
				t.Fatal("checked during active work")
			}
			tr.active--
			g.tick()
			synctest.Wait()
			g.tick()
			synctest.Wait()
			if checks.Load() != 1 || wakes.Load() != 0 {
				t.Fatal("expected one immediate observation without a wake")
			}

			// A request arriving during observation must re-read the result.
			ready := make(chan bool, 1)
			go func() { ready <- g.ready(t.Context(), tr, dir, true) == nil }()
			synctest.Wait()
			if len(ready) != 0 || wakes.Load() != 0 {
				t.Fatal("request did not wait for the observation")
			}
			time.Sleep(time.Second)
			close(release)
			synctest.Wait()
			if !<-ready || tr.last != time.Now() {
				t.Fatal("lost request or did not restart the quiet interval")
			}
			if mixed && wakes.Load() != 1 || !mixed && wakes.Load() != 0 {
				t.Fatal("only a partial start needs a wake", wakes.Load())
			}
		})
	}
}

func TestIdleObservationBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{NewStateBase: t.TempDir(), LegacyStateBase: t.TempDir()}
		dir, err := state.Dir(s.NewStateBase, "sf-pending")
		if err != nil {
			t.Fatal(err)
		}
		if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), state.Manifest{Project: "sf-pending", WantRunning: true}); err != nil {
			t.Fatal(err)
		}
		p := state.Idle{Minutes: 30, Pending: true, Containers: []string{"web"}}
		if err := p.Save(dir); err != nil {
			t.Fatal(err)
		}
		g := &idleGateway{s: s, projects: new(sync.Map), started: time.Now()}
		var calls int
		g.transition = func(_ context.Context, _ string, action lifecycle.IdleAction, _ time.Time) error {
			if action == lifecycle.IdleWake {
				return p.Awake(dir)
			}
			calls++
			return errors.New("still mixed")
		}
		check := func(want int) {
			t.Helper()
			g.tick()
			synctest.Wait()
			if calls != want {
				t.Fatalf("observed %d times, want %d", calls, want)
			}
		}
		check(1)
		for i, delay := range []time.Duration{10, 20, 40, 60, 60} {
			time.Sleep(delay*time.Second - time.Nanosecond)
			check(i + 1)
			time.Sleep(time.Nanosecond)
			check(i + 2)
		}
		if g.ready(t.Context(), g.traffic("sf-pending"), dir, true) != nil {
			t.Fatal("backoff blocked a real request")
		}
		if err := p.Save(dir); err != nil {
			t.Fatal(err)
		}
		check(7)
	})
}

// Recording a different entry does not change the prepared Compose
// digest. A reload must also refresh the gateway's own choice of port.
func TestIdleEntryReload(t *testing.T) {
	for _, backend := range []string{"host", "caddy"} {
		t.Run(backend, func(t *testing.T) {
			base := t.TempDir()
			srv, err := New(base, t.TempDir(), "test", 0)
			if err != nil {
				t.Fatal(err)
			}
			defer srv.Close()
			g := &idleGateway{s: srv, projects: new(sync.Map)}
			const project = "sf-reload"
			dir, err := state.Dir(base, project)
			if err != nil {
				t.Fatal(err)
			}
			m := state.Manifest{Root: t.TempDir(), Project: project, Hostname: "branch.localhost", WantRunning: true, ConfigSHA256: "unchanged"}
			var calls [2]atomic.Int32
			for i, name := range []string{"web", "api"} {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls[i].Add(1)
					io.WriteString(w, name)
				}))
				defer server.Close()
				u, _ := url.Parse(server.URL)
				port, _ := strconv.Atoi(u.Port())
				m.Ports = append(m.Ports, state.PortAlloc{Service: name, Target: 3000, Host: port})
			}
			if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
				t.Fatal(err)
			}
			model := `{"services":{"web":{"ports":[{"target":3000}]},"api":{"ports":[{"target":3000}]}}}`
			if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(model), 0600); err != nil {
				t.Fatal(err)
			}
			if err := (state.Idle{Minutes: 30}).Save(dir); err != nil {
				t.Fatal(err)
			}
			selectEntry := func(name string) {
				t.Helper()
				k := knowledge.Knowledge{Entry: &knowledge.Entry{Service: name, Port: 3000}}
				if err := k.Save(filepath.Join(m.Root, ".stackfork", "knowledge.json")); err != nil {
					t.Fatal(err)
				}
			}
			reload := func(version string) {
				t.Helper()
				if backend == "host" {
					if err := state.WritePrivate(filepath.Join(proxy.Dir(base), "host.json"), map[string]string{"Generation": version}); err != nil {
						t.Fatal(err)
					}
					if err := state.WritePrivate(filepath.Join(proxy.Dir(base), "host-ready"), version); err != nil {
						t.Fatal(err)
					}
				} else {
					if err := proxy.WriteCaddyfile(base, nil, "bridge", 8080); err != nil {
						t.Fatal(err)
					}
					stamp := time.Unix(1000+int64(version[0]), 0)
					if err := os.Chtimes(proxy.CaddyfilePath(base), stamp, stamp); err != nil {
						t.Fatal(err)
					}
				}
			}
			visit := func(status int, want string) {
				t.Helper()
				r := httptest.NewRequest("GET", "http://"+m.Hostname+"/app", nil)
				r.Header.Set("X-Stackfork-Project", project)
				w := httptest.NewRecorder()
				g.ServeHTTP(w, r)
				if w.Code != status || (status == 200 && w.Body.String() != want) {
					t.Fatalf("entry %s reached %q (status %d)", want, w.Body.String(), w.Code)
				}
			}
			if err := os.MkdirAll(proxy.Dir(base), 0700); err != nil {
				t.Fatal(err)
			}
			selectEntry("web")
			reload("one")
			visit(200, "web")
			selectEntry("api")
			// The existing table still serves web. Resolve the new entry
			// once the next revision arrives, not on each request.
			visit(200, "web")
			reload("two")
			visit(200, "api")
			visit(200, "api")
			selectEntry("missing")
			reload("unavailable")
			visit(503, "")
			selectEntry("web")
			reload("back")
			visit(200, "web")
			marker := proxy.CaddyfilePath(base)
			if backend == "host" {
				marker = filepath.Join(proxy.Dir(base), "host-ready")
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			selectEntry("api")
			visit(200, "api")
			selectEntry("web")
			visit(200, "web")
			if calls[0].Load() != 4 || calls[1].Load() != 3 {
				t.Fatal("unexpected backend visits")
			}
		})
	}
}
