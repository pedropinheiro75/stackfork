package dashboard

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// Only the watch.lock owner serves enrolled routes. Keep app traffic on a
// separate listener: an app can never reach the dashboard's API through it.
type idleGateway struct {
	s          *Server
	server     *http.Server
	withdraw   func()
	projects   *sync.Map
	exited     chan struct{}
	started    time.Time
	probe      string
	transition func(context.Context, string, lifecycle.IdleAction, time.Time) error
}

type traffic struct {
	mu           sync.Mutex
	active       int
	last         time.Time
	routeLost    bool
	observeDelay time.Duration
	flight       *transition
	hash         string
	revision     string
	port         int
}

type idleFailure struct {
	at     time.Time
	action lifecycle.IdleAction
}

// idleProblem is the last sleep or wake that failed: the words beside the
// state and the sentence on the card. Keep Docker output out of both. A manual
// change to the manifest supersedes any failure from the previous launch.
func (s *Server) idleProblem(in *inventory.Instance) (problem, warning string) {
	v, ok := s.idleFailures.Load(in.Project)
	if !ok || in.IdleMinutes == 0 || !in.WantRunning {
		return "", ""
	}
	failure := v.(idleFailure)
	if in.Used.After(failure.at) {
		return "", ""
	}
	if failure.action == lifecycle.IdleObserve {
		if !in.IdlePending {
			return "", ""
		}
		// The state already says that nothing confirmed the operation.
		return "", "Could not confirm the service state. Check the services or start the branch manually."
	}
	if failure.action == lifecycle.IdleWake {
		if !in.Sleeping && !in.IdlePending {
			return "", ""
		}
		return inventory.WakeFailed, "URL wake failed. Check the services and try Start manually."
	}
	return "Sleep failed", "Auto sleep failed. Check the services and the dashboard log."
}

type transition struct {
	done   chan struct{}
	waking bool
	err    error
}

func (g *idleGateway) traffic(project string) *traffic {
	v, _ := g.projects.LoadOrStore(project, &traffic{last: g.started})
	return v.(*traffic)
}

// The watcher retains its traffic records across listener failures. A
// request or a wake that started on the old listener can still be active.
func (s *Server) ensureIdleGateway(g *idleGateway, projects *sync.Map, dockerUp bool) *idleGateway {
	if g != nil {
		select {
		case <-g.exited:
		default:
			return g
		}
	}
	select {
	case <-s.done:
		if g != nil {
			g.close()
		}
		return nil
	default:
	}
	next := s.startIdleGateway(projects)
	if proxy.UsesHost(s.NewStateBase) || dockerUp {
		if next != nil {
			next.refresh()
		} else if g != nil {
			// Withdraw the dead target even when the first retry fails.
			g.refresh()
		}
	}
	return next
}

func (s *Server) startIdleGateway(projects *sync.Map) *idleGateway {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Printf("idle listener: %v", err)
		return nil
	}
	token, err := randomToken()
	if err != nil {
		ln.Close()
		log.Print("cannot create idle probe")
		return nil
	}
	release, err := lifecycle.RegisterGateway(s.NewStateBase, ln.Addr().(*net.TCPAddr).Port)
	if err != nil {
		ln.Close()
		log.Printf("cannot register idle listener: %v", err)
		return nil
	}
	g := &idleGateway{
		s: s, started: time.Now(), probe: token, transition: lifecycle.IdleTransition,
		projects: projects, exited: make(chan struct{}),
	}
	g.withdraw = func() {
		if err := release(); err != nil {
			log.Printf("withdraw idle listener: %v", err)
		}
	}
	g.server = &http.Server{Handler: g, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	go func() {
		err := g.server.Serve(ln)
		g.withdraw()
		// Let a current response finish but retire old idle connections.
		g.server.SetKeepAlivesEnabled(false)
		close(g.exited)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("idle listener: %v", err)
		}
	}()
	return g
}

func (g *idleGateway) refresh() {
	for _, dir := range lifecycle.InstanceDirs(g.s.NewStateBase, g.s.LegacyStateBase) {
		if p, _ := state.ReadIdle(dir); p.Minutes > 0 {
			lifecycle.ReloadDashboardProxyIfRunning(os.Stderr, g.s.NewStateBase, g.s.LegacyStateBase)
			return
		}
	}
}

func (g *idleGateway) close() {
	g.withdraw()
	g.refresh()
	g.server.Close()
}

func meaningful(r *http.Request) bool {
	if r.Method != "GET" && r.Method != "HEAD" {
		return true
	}
	return !lifecycle.IdleProbePath(r.URL.Path) && !strings.HasPrefix(r.UserAgent(), "kube-probe/")
}

func (g *idleGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	project := r.Header.Get("X-Stackfork-Project")
	dir, _, _, m, err := g.s.resolveInstance(project)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	name, err := identity.BrowserHostname(project, m.Hostname)
	host, _, splitErr := net.SplitHostPort(r.Host)
	if splitErr != nil {
		host = r.Host
	}
	if err != nil || !strings.EqualFold(host, name) || project != m.Project || !m.WantRunning || len(m.Routes)+len(m.HostProcs) > 0 {
		http.NotFound(w, r)
		return
	}
	if r.Method == "HEAD" && r.Header.Get("X-Stackfork-Probe") == g.probe && g.probe != "" {
		w.Header().Set("X-Stackfork-Probe", g.probe)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	t := g.traffic(project)
	t.mu.Lock()
	active := meaningful(r)
	if active {
		t.active++
		defer func() {
			t.mu.Lock()
			t.active--
			t.observeDelay = 0
			t.last = time.Now()
			t.mu.Unlock()
		}()
	}
	// A recorded entry can change without a new Compose snapshot.
	revision := proxy.RouteRevision(g.s.NewStateBase)
	if t.hash != m.ConfigSHA256 || t.port == 0 || revision == "" || t.revision != revision {
		t.port, err = lifecycle.IdlePort(dir, m)
		t.hash = m.ConfigSHA256
		t.revision = revision
	}
	port := t.port
	t.mu.Unlock()
	if err == nil && port != 0 {
		err = g.ready(r.Context(), t, dir, active)
	}
	if errors.Is(err, lifecycle.ErrIdleChanged) {
		http.Error(w, "Environment changed. Check the branch and run stackfork up to start it manually.", http.StatusServiceUnavailable)
		return
	}
	if err != nil || port == 0 {
		w.Header().Set("Retry-After", "5")
		http.Error(w, "Environment unavailable. Check Stackfork and try again.", http.StatusServiceUnavailable)
		return
	}
	target := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}
	rp := httputil.NewSingleHostReverseProxy(target)
	r.Header.Del("X-Stackfork-Project")
	r.Header.Del("X-Stackfork-Probe")
	rp.ServeHTTP(w, r) // includes upgraded connections and streaming responses
}

var errIdleUnavailable = errors.New("environment unavailable")

// A cancelled client stops waiting without cancelling another client's wake.
// Never retry an application request: its body goes upstream exactly once.
func (g *idleGateway) ready(ctx context.Context, t *traffic, dir string, active bool) error {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for {
		t.mu.Lock()
		f := t.flight
		if f == nil {
			p, err := state.ReadIdle(dir)
			if err != nil || p.Minutes == 0 {
				t.mu.Unlock()
				return errIdleUnavailable
			}
			if !p.Reserved() {
				t.mu.Unlock()
				return nil
			}
			if active {
				// A long stop and the visit's deadline can finish together.
				// Do not start a wake for a visit that already timed out.
				if ctx.Err() != nil {
					t.mu.Unlock()
					return ctx.Err()
				}
				f = g.begin(t, dir, lifecycle.IdleWake)
			}
		}
		t.mu.Unlock()
		if !active {
			return errIdleUnavailable
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.done:
			if f.waking {
				return f.err
			}
		}
	}
}

// begin runs with t.mu held. Neither Docker nor a slow client holds the mutex.
func (g *idleGateway) begin(t *traffic, dir string, action lifecycle.IdleAction) *transition {
	f := &transition{done: make(chan struct{}), waking: action == lifecycle.IdleWake}
	t.flight = f
	last := t.last
	go func() {
		budget := 75 * time.Second
		switch action {
		case lifecycle.IdleSleep:
			// Bound the whole operation. The lifecycle applies a shorter
			// deadline based on the exact services it is about to stop.
			budget = 15 * time.Minute
		case lifecycle.IdleObserve:
			// Leave time for a waiting request to wake a partial stack.
			budget = 10 * time.Second
		}
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		started := time.Now()
		f.err = g.transition(ctx, dir, action, last)
		busy := errors.Is(f.err, state.ErrLocked) || errors.Is(f.err, runs.ErrBusy) || errors.Is(f.err, lifecycle.ErrIdleStopping)
		if g.s != nil && !busy {
			g.recordIdleResult(dir, action, started, f.err)
		}
		if f.err != nil && !busy {
			log.Printf("idle %s (%s): %v", filepath.Base(dir), action, f.err)
		}
		t.mu.Lock()
		t.flight = nil
		if action == lifecycle.IdleObserve && f.err != nil && !busy {
			t.observeDelay = min(time.Minute, max(10*time.Second, 2*t.observeDelay))
		} else {
			t.observeDelay = 0
		}
		if f.err != nil || action != lifecycle.IdleSleep {
			t.last = time.Now()
		}
		close(f.done)
		t.mu.Unlock()
	}()
	return f
}

func (g *idleGateway) recordIdleResult(dir string, action lifecycle.IdleAction, started time.Time, result error) {
	project := filepath.Base(dir)
	failures := &g.s.idleFailures
	if action == lifecycle.IdleObserve {
		p, err := state.ReadIdle(dir)
		if err != nil {
			return
		}
		// Confirming sleep after a failed wake does not repair the wake.
		if old, ok := failures.Load(project); ok && old.(idleFailure).action == lifecycle.IdleWake && p.Reserved() {
			return
		}
		if result == nil && p.Pending {
			return
		}
	}
	if action == lifecycle.IdleSleep {
		// Compose can report an error even when the final status check
		// confirmed sleep. The caller still logs the command error.
		if p, err := state.ReadIdle(dir); err == nil && p.Sleeping() {
			if old, ok := failures.Load(project); result != nil && ok && old.(idleFailure).action == lifecycle.IdleWake {
				return // a stale sleep cannot resolve a failed wake
			}
			failures.Delete(project)
			return
		}
		if result == nil {
			return // skipped sleep
		}
	}
	if result != nil {
		failures.Store(project, idleFailure{at: started, action: action})
		return
	}
	failures.Delete(project)
}

// The host proxy can serve several apps directly during the same outage.
// Check its installed routes even for branches whose idle probe isn't due.
func (g *idleGateway) directHosts() map[string]bool {
	base := g.s.NewStateBase
	port, err := proxy.ReadPort(base)
	if err != nil {
		return nil
	}
	direct := make(map[string]bool)
	for host, route := range proxy.AcknowledgedHostRoutes(base, port) {
		if route.IdleProject == "" {
			direct[host] = true
		}
	}
	return direct
}

func (g *idleGateway) tick() {
	direct := g.directHosts()
	for _, dir := range lifecycle.InstanceDirs(g.s.NewStateBase, g.s.LegacyStateBase) {
		p, err := state.ReadIdle(dir)
		if err != nil {
			continue
		}
		eligible := p.Eligible(time.Now())
		// A lease expires without a policy write. Remember direct traffic
		// gaps during the lease, but wait for expiry before probing.
		checkDirect := len(direct) > 0 && p.Minutes > 0 && !p.Pinned && !p.Reserved()
		if !p.Pending && !eligible && !checkDirect {
			continue
		}
		project := filepath.Base(dir)
		t := g.traffic(project)
		if g.s.ActionLocked(project) || runs.Busy(dir) || state.Held(filepath.Join(dir, ".lock")) {
			t.mu.Lock()
			t.last = time.Now()
			t.mu.Unlock()
			continue
		}
		t.mu.Lock()
		if p.Pending {
			// Check a previous operation without waiting for a quiet
			// interval or sending a request through the app route.
			if t.active == 0 && t.flight == nil && time.Since(t.last) >= t.observeDelay {
				g.begin(t, dir, lifecycle.IdleObserve)
			}
			t.mu.Unlock()
			continue
		}
		t.observeDelay = 0
		// The proxy can serve the app directly while registration is
		// down. Only count quiet time observed by this listener.
		if t.last.Before(g.started) {
			t.last = g.started
		}
		quiet := time.Duration(p.Minutes) * time.Minute
		due := eligible && t.active == 0 && t.flight == nil && (t.routeLost || time.Since(t.last) >= quiet)
		t.mu.Unlock()
		if !due && len(direct) == 0 {
			continue
		}
		m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
		if err != nil || m == nil || !m.WantRunning || m.Project != project {
			continue
		}
		host, err := identity.BrowserHostname(project, m.Hostname)
		if direct[host] {
			t.mu.Lock()
			t.routeLost = true
			t.mu.Unlock()
			continue
		}
		if !due {
			continue
		}
		routed := err == nil && g.routed(host)
		t.mu.Lock()
		switch {
		case !routed:
			t.routeLost = true
		case t.routeLost:
			// A direct route could have served traffic right up to this
			// probe. Start observing a full interval from confirmation.
			t.routeLost = false
			t.last = time.Now()
		case t.active == 0 && t.flight == nil && time.Since(t.last) >= quiet:
			g.begin(t, dir, lifecycle.IdleSleep)
		}
		t.mu.Unlock()
	}
}

// Prove that this exact listener will receive the next request before stop.
func (g *idleGateway) routed(host string) bool {
	port, err := proxy.ReadPort(g.s.NewStateBase)
	if err != nil {
		return false
	}
	if port < 1 || port > 65535 {
		return false
	}
	req, _ := http.NewRequest("HEAD", fmt.Sprintf("http://127.0.0.1:%d/", port), nil)
	req.Host = host
	req.Header.Set("X-Stackfork-Probe", g.probe)
	// Close the probe from the dashboard side. If the proxy closes first,
	// TIME_WAIT can delay an exclusive bind after a crash. Keep other
	// clients' idle connections out of this cleanup.
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	client := http.Client{
		Transport:     transport,
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 204 && resp.Header.Get("X-Stackfork-Probe") == g.probe
}
