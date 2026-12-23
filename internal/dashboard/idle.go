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
	transition func(context.Context, string, bool, time.Time) error
}

type traffic struct {
	mu        sync.Mutex
	active    int
	last      time.Time
	routeLost bool
	flight    *transition
	hash      string
	port      int
}

type idleFailure struct {
	at   time.Time
	wake bool
}

// Keep Docker output out of the card. A manual change to the manifest
// supersedes any failure from the previous launch.
func (s *Server) idleWarning(in *inventory.Instance) string {
	v, ok := s.idleFailures.Load(in.Project)
	if !ok || in.IdleMinutes == 0 || !in.WantRunning {
		return ""
	}
	failure := v.(idleFailure)
	if in.Used.After(failure.at) {
		return ""
	}
	if failure.wake {
		if !in.Sleeping && !in.IdlePending {
			return ""
		}
		return "URL wake failed. Check the services and try Start manually."
	}
	return "Auto sleep failed. Check the services and the dashboard log."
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
			lifecycle.ReloadProxyIfRunning(os.Stderr, g.s.NewStateBase, g.s.LegacyStateBase)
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
	switch strings.TrimSuffix(strings.ToLower(r.URL.Path), "/") {
	case "/health", "/healthz", "/ready", "/readyz", "/livez", "/metrics", "/favicon.ico":
		return false
	}
	return !strings.HasPrefix(r.UserAgent(), "kube-probe/")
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
			t.last = time.Now()
			t.mu.Unlock()
		}()
	}
	if t.hash != m.ConfigSHA256 || t.port == 0 {
		t.port, err = lifecycle.IdlePort(dir, m)
		t.hash = m.ConfigSHA256
	}
	port := t.port
	t.mu.Unlock()
	if err != nil || port == 0 || !g.ready(r.Context(), t, dir, active) {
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

// A cancelled client stops waiting without cancelling another client's wake.
// Never retry an application request: its body goes upstream exactly once.
func (g *idleGateway) ready(ctx context.Context, t *traffic, dir string, active bool) bool {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	for {
		t.mu.Lock()
		f := t.flight
		if f == nil {
			p, err := state.ReadIdle(dir)
			if err != nil || p.Minutes == 0 {
				t.mu.Unlock()
				return false
			}
			if !p.Reserved() {
				t.mu.Unlock()
				return true
			}
			if active {
				f = g.begin(t, dir, true)
			}
		}
		t.mu.Unlock()
		if !active {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-f.done:
			if f.waking {
				return f.err == nil
			}
		}
	}
}

// begin runs with t.mu held. Neither Docker nor a slow client holds the mutex.
func (g *idleGateway) begin(t *traffic, dir string, wake bool) *transition {
	f := &transition{done: make(chan struct{}), waking: wake}
	t.flight = f
	last := t.last
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 75*time.Second)
		defer cancel()
		started := time.Now()
		f.err = g.transition(ctx, dir, wake, last)
		if g.s != nil && !errors.Is(f.err, state.ErrLocked) && !errors.Is(f.err, runs.ErrBusy) {
			project := filepath.Base(dir)
			switch {
			case f.err != nil:
				g.s.idleFailures.Store(project, idleFailure{at: started, wake: wake})
			case wake:
				g.s.idleFailures.Delete(project)
			default:
				// A skipped sleep also returns nil. Clear the warning
				// only after the stop was confirmed.
				if p, err := state.ReadIdle(dir); err == nil && p.Sleeping() {
					g.s.idleFailures.Delete(project)
				}
			}
		}
		if f.err != nil {
			log.Printf("idle %s (wake=%t): %v", filepath.Base(dir), wake, f.err)
		}
		t.mu.Lock()
		t.flight = nil
		if f.err != nil || wake {
			t.last = time.Now()
		}
		close(f.done)
		t.mu.Unlock()
	}()
	return f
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
		if err != nil || !p.Pending && !p.Eligible(time.Now()) {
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
		// The proxy can serve the app directly while registration is
		// down. Only count quiet time observed by this listener.
		if t.last.Before(g.started) {
			t.last = g.started
		}
		quiet := time.Duration(p.Minutes) * time.Minute
		due := t.active == 0 && t.flight == nil && (t.routeLost || time.Since(t.last) >= quiet)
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
			g.begin(t, dir, false)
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
	client := http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == 204 && resp.Header.Get("X-Stackfork-Probe") == g.probe
}
