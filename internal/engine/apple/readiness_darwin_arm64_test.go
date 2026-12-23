//go:build enginevm

package apple

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
)

// Only probes, fixed test chunks and the shared wake steps reach the guest. No client headers
// or destinations pass through the relay. Closing ready publishes link to both handlers.
type readiness struct {
	loss            *launcherLoss
	checkCLI        inventoryCheck
	wakePath        string
	idleProject     string
	primaryPort     *forward.Port
	replacement     *readiness
	hostname, other string
	written         string
	previous        string
	inventory       *launchInventory
	budget          guest.Budget
	host            *session.Host
	connection      atomic.Pointer[powerConn]
	warmProbe       bool
	readWake        bool
	stalePaths      []string
	partialWrite    bool
	interruptWake   bool
	retryInPlace    bool
	suspend         bool
	loseAPI         bool
	changed         atomic.Bool
	mode            byte
	visits          atomic.Uint32
	admitted        atomic.Uint32
	link            *relay.Link
	pair            *projectPair
	launch          *launch
	idle            *idleProbe
	route           forward.Route
	transport       *http.Transport
	addr            string
	path            string
	started         time.Time
	wake            chan struct{}
	accepted        chan struct{}
	truncated       atomic.Bool
	pending         chan struct{}
	ready           chan struct{}
	results         chan int
}

func (g *readiness) serve(ctx context.Context, route forward.Route, c net.Conn) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	host := g.hostname
	if g.pair != nil && route == g.pair.first {
		g.pair.visits.Add(1)
		host = firstHost
	} else if route != g.route {
		return
	} else {
		// Count even a request that arrives before the session opens.
		g.visits.Add(1)
	}
	if c.SetDeadline(deadline) != nil {
		return
	}
	r, err := http.ReadRequest(bufio.NewReader(c))
	if err != nil {
		return
	}
	defer r.Body.Close()
	if g.mode == probe.RoundTrip {
		if r.Method != "POST" || r.ContentLength != probe.Length {
			return
		}
	} else if g.mode == probe.UploadClose && r.Method == "POST" {
		if r.ContentLength != 8 {
			return
		}
	} else if r.Method != "GET" || r.Body != http.NoBody {
		return
	}
	if g.idleProject != "" && r.Header.Get("X-Stackfork-Project") != g.idleProject {
		return
	}
	if r.Host != host || !strings.HasPrefix(r.RequestURI, g.path) {
		return
	}
	token := strings.TrimPrefix(r.RequestURI, g.path)
	if len(token) != 32 {
		return
	}
	if _, err := hex.DecodeString(token); err != nil {
		return
	}
	if g.mode == stopPending {
		g.joinLaunch(ctx, c, token)
		return
	}
	wire := g.connection.Load()
	if wire == nil || !wire.check() {
		return
	}
	// A refused call closes the upstream without a reply.
	_ = wire.boot.Run(ctx, relayRoute(route), func(ctx context.Context) error {
		g.dispatch(ctx, route, c, token, r)
		return nil
	})
}

func (g *readiness) dispatch(ctx context.Context, route forward.Route, c net.Conn, token string, r *http.Request) {
	if g.pair != nil {
		g.serveProject(ctx, route, c, token)
		return
	}
	if g.launch != nil {
		g.joinLaunch(ctx, c, token)
		return
	}
	id := g.admitted.Add(1)
	if g.mode == probe.UploadClose && (id == 1) != (r.Method == "POST") {
		return
	}
	switch id {
	case 1:
		close(g.wake)
	case 2:
	default:
		return
	}
	select {
	case g.pending <- struct{}{}:
	case <-ctx.Done():
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-g.ready:
		if g.mode == probe.RoundTrip || (id == 1 && g.clientLeaves()) {
			g.stream(ctx, c, byte(id), token, r)
			return
		}
		body, err := g.link.Call(ctx, byte(id), []byte(token))
		if err != nil {
			return
		}
		fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
	}
}

func (g *readiness) get(ctx context.Context, host, path string) int {
	return g.getValue(ctx, host, path, "")
}

func (g *readiness) getValue(ctx context.Context, host, path, previous string) int {
	label := "second:"
	if host == firstHost {
		label = "first:"
		if g.mode == probe.SharedWake {
			label = "peer:"
		}
	} else if probe.UsesAPI(g.mode) {
		label = "api:"
	}

	method := http.MethodGet
	var data io.Reader
	token := strings.TrimPrefix(path, g.path)
	if g.mode == probe.RoundTrip && len(token) == 32 {
		method = http.MethodPost
		data = payload(token)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://"+g.addr+path, data)
	if err != nil {
		return 0
	}
	req.Host = host
	res, err := g.transport.RoundTrip(req)
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusOK {
		if g.mode == probe.RoundTrip {
			if !verifyStream(res.Body, token) {
				return -1
			}
			return res.StatusCode
		}
		if g.mode == probe.ClientClose && res.ContentLength < 0 {
			var b [4]byte
			if _, err := io.ReadFull(res.Body, b[:]); err != nil || string(b[:]) != "part" {
				return -1
			}
			// Close the incomplete response while the second request is pending.
			return closedAfterPrefix
		}
		body, err := io.ReadAll(io.LimitReader(res.Body, relay.Limit+1))
		want := label + token
		if previous != "" {
			want += ":" + previous
		}
		if err != nil || string(body) != want {
			return -1
		}
	}
	return res.StatusCode
}

func (g *readiness) probePath() string {
	var b [16]byte
	rand.Read(b[:])
	return g.path + hex.EncodeToString(b[:])
}

func (g *readiness) request(t *testing.T, ctx context.Context) {
	t.Helper()
	path := g.probePath
	if g.get(ctx, g.other, path()) != http.StatusNotFound ||
		g.get(ctx, g.hostname, "/health") != http.StatusBadGateway ||
		g.get(ctx, g.hostname, g.path+strings.Repeat("z", 32)) != http.StatusBadGateway ||
		g.admitted.Load() != 0 {
		t.Fatal("unrelated request reached the launch gate")
	}
	if g.pair != nil {
		if g.get(ctx, firstHost, g.path+strings.Repeat("z", 32)) != http.StatusBadGateway || g.admitted.Load() != 0 {
			t.Fatal("malformed first project probe triggered launch")
		}
		host := firstHost
		if probe.Retires(g.mode) {
			host = g.hostname
		}
		g.started = time.Now()
		first := path()
		if g.mode == probe.SharedWake && g.inventory != nil {
			g.written = strings.TrimPrefix(first, g.path)
		}
		go func() { g.results <- g.get(ctx, host, first) }()
		select {
		case <-g.wake:
		case code := <-g.results:
			t.Fatalf("first project failed before launch: %d", code)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		return
	}
	g.started = time.Now()
	// Only the first write may carry a value from the Docker trial.
	// Reads always carry a fresh token, never their expected value.
	first := path()
	if g.written != "" {
		first = g.path + g.written
	}
	if !g.readWake {
		g.written = strings.TrimPrefix(first, g.path)
	}
	if g.readWake {
		if g.wakePath != "" {
			first = g.wakePath
		}
		go func() { g.results <- g.getValue(ctx, g.hostname, first, g.previous) }()
		if g.loss != nil {
			// The supervisor already authenticated this replacement.
			return
		}
	} else if g.mode == probe.UploadClose {
		go func() { g.results <- g.abortUpload(ctx, path()) }()
	} else {
		go func() { g.results <- g.get(ctx, g.hostname, first) }()
	}
	select {
	case <-g.wake:
		if g.wakePath != "" && g.path+g.launch.trigger != g.wakePath {
			t.Fatal("a different request claimed the wake")
		}
		// On a restored disk, wait for the first reply before sending the second probe.
		if !g.warmProbe {
			go func() { g.results <- g.getValue(ctx, g.hostname, path(), g.previous) }()
		}
	case code := <-g.results:
		t.Fatalf("response before launch: %d", code)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func (g *readiness) confirm(t *testing.T, ctx context.Context, client *control.Client) {
	t.Helper()
	if probe.Retires(g.mode) {
		g.stopResponse(t, ctx, client)
		return
	}
	if g.pair != nil {
		g.confirmProjects(t, ctx)
		return
	}
	if g.launch == nil {
		g.waitPending(t, ctx)
	} else if g.loseAPI {
		g.inventory.checkRunning(t, ctx, g, client)
	}
	close(g.ready)
	count := 2
	if g.interrupted() || g.warmProbe {
		count = 1
	}
	closed := false
	for range count {
		select {
		case code := <-g.results:
			if code == -1 {
				t.Fatal("wrong guest HTTP body")
			}
			if g.clientLeaves() && !closed && code == closedAfterPrefix {
				closed = true
				continue
			}
			if code != http.StatusOK {
				t.Fatal("unexpected status", code)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if g.mode == probe.UploadClose && !g.truncated.Load() {
		t.Fatal("expected a truncated upload at the host")
	}
	if g.clientLeaves() && !closed {
		t.Fatal("missing partial response")
	}
	if g.mode != probe.Normal {
		return
	}
	if g.warmProbe {
		cold := time.Since(g.started)
		g.launch.checkOne(t, ctx, nil)
		// Exercise the old path while this boot is ready to serve.
		for _, path := range g.stalePaths {
			if code := g.get(ctx, g.hostname, path); code != http.StatusBadGateway || g.admitted.Load() != 1 {
				t.Fatal("accepted a previous launch path", code)
			}
		}
		if len(g.stalePaths) == 2 && g.get(ctx, firstHost, g.probePath()) != http.StatusBadGateway {
			t.Fatal("stopped peer answered during retry")
		}
		times := make([]time.Duration, g.seriesRequests()-1)
		for i := range times {
			if i == 1 && !g.readWake {
				checkIdleGap(t, ctx, client)
			}
			path := g.probePath()
			start := time.Now()
			if code := g.getValue(ctx, g.hostname, path, g.previous); code != http.StatusOK {
				t.Fatalf("restored read %d returned %d", i+1, code)
			}
			times[i] = time.Since(start)
			g.launch.checkOne(t, ctx, nil)
		}
		t.Logf("generation %d, first reply %s, %d warm replies %v", g.route.Generation, cold, len(times), times)
		code := g.get(ctx, g.hostname, g.probePath())
		if code != http.StatusBadGateway || g.admitted.Load() != 1+g.seriesRequests() || g.launch.served.Load() != g.seriesRequests() {
			t.Fatalf("read limit: HTTP %d, admitted %d, served %d", code, g.admitted.Load(), g.launch.served.Load())
		}
		return
	}
	t.Logf("generation %d, first request to both guest HTTP replies %s", g.route.Generation, time.Since(g.started))
}

// The first request after sleep already consumes a read. Only the
// restore boot also has a write on slot one.
func (g *readiness) seriesRequests() uint32 {
	if g.readWake {
		return relay.SeriesLimit
	}
	return 1 + relay.SeriesLimit
}

func TestColdReadiness(t *testing.T)       { runCold(t, probe.Normal) }
func TestInterruptedResponse(t *testing.T) { runCold(t, probe.InterruptResponse) }

func TestInterruptedUpload(t *testing.T) { runCold(t, probe.InterruptUpload) }

func (g *readiness) interrupted() bool {
	return g.mode == probe.InterruptResponse || g.mode == probe.InterruptUpload
}

func reserve(t *testing.T, service forward.Service) *forward.Port {
	t.Helper()
	port, err := forward.Reserve(service, 0)
	if err != nil {
		t.Fatal(err)
	}
	releasePort(t, port)
	return port
}

func releasePort(t *testing.T, port *forward.Port) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := port.Close(ctx); err != nil {
			t.Error(err)
		}
	})
}

type firstBootFault byte

const (
	noFault firstBootFault = iota
	suspendHost
	loseAPI
	interruptWake
	stopBeforeRetry
	retryInPlace
)

func TestAPILoss(t *testing.T) { runScenario(t, probe.Normal, loseAPI) }

func runCold(t *testing.T, mode byte) { runScenario(t, mode, noFault) }

func runScenario(t *testing.T, mode byte, fault firstBootFault) {
	profile := coldProfile{hostname: "api.localhost", other: "other.localhost"}
	if probe.UsesAPI(mode) {
		profile.plan = plannedAPI(t)
		profile.hostname = profile.plan.Services[0].Name + ".localhost"
	}
	runProfile(t, mode, fault, profile)
}

type inventoryCheck func(view *launchInventory, retired bool)
type checkoutChecks struct {
	inventory inventoryCheck
	afterExit func(*readiness, recovery.Phase)
	offerWake func(*readiness, *readiness) string
}
type publishCheckout func(*testing.T, []proxy.Route) (string, checkoutChecks)

type coldProfile struct {
	loss            *launcherLoss
	initialValue    string
	reserved        *forward.Port
	publish         publishCheckout
	plan            composeplan.Plan
	hostname, other string
	disk            string
	partialWrite    bool
}

func serveRoutes(t *testing.T, routes []proxy.Route) string {
	t.Helper()
	listener, err := proxy.ListenLoopback(0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	addr := listener.Addr().(*net.TCPAddr)
	if addr.IP.String() != "127.0.0.1" {
		t.Fatal("unexpected proxy address")
	}
	h, err := proxy.HostHandler(addr.Port, routes)
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: h, ReadHeaderTimeout: 2 * time.Second, IdleTimeout: 2 * time.Second}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Error(err)
		}
		if err := <-done; err != http.ErrServerClosed {
			t.Error(err)
		}
	})
	return addr.String()
}

func runProfile(t *testing.T, mode byte, fault firstBootFault, profile coldProfile) {
	budget := fixtureBudget()
	if len(profile.plan.Services) > 0 {
		budget = profile.plan.Services[0].Budget
	}
	// Only the checkout test recovers a disk and then boots its backup.
	phases := []string{"", ""}
	if mode == probe.SharedWake {
		phases = []string{""}
		if profile.disk != "" {
			phases[0] = "checkout-shared"
			if fault == retryInPlace {
				phases[0] = probe.RetryPhase
			} else if fault == stopBeforeRetry {
				phases[0] = "checkout-fail"
			} else if fault == interruptWake {
				phases = []string{"checkout-fail", "checkout-retry"}
			}
		}
	} else if profile.disk != "" {
		phases = []string{"checkout-interrupt", "checkout-recover", "checkout-restore", "checkout-wake"}
	}
	var host session.Host
	var prior *readiness
	service := forward.Service{Project: [32]byte{1}, Slot: 1}
	port := profile.reserved
	if port == nil {
		port = reserve(t, service)
	}
	routes := []proxy.Route{{Hostname: profile.hostname, Target: port.Address()}}
	var first *forward.Port
	if probe.Shared(mode) {
		first = reserve(t, firstService())
		routes = append(routes, proxy.Route{Hostname: firstHost, Target: first.Address()})
	}
	var addr string
	var checks checkoutChecks
	if profile.publish == nil {
		addr = serveRoutes(t, routes)
	} else {
		addr, checks = profile.publish(t, routes)
	}
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	var dir string
	var saved, peer recovery.Record
	if journalMode(mode) {
		dir, saved, peer = newJournal(t, service.Project)
	}
	var checkBackup func()
	for i, phase := range phases {
		generation := uint64(i + 1)
		// The peer was stopped explicitly. Retry only the failed API.
		bootMode := mode
		if phase == "checkout-retry" {
			bootMode = probe.Normal
		}
		readWake := phase == "checkout-wake" || phase == "checkout-retry"
		g := &readiness{checkCLI: checks.inventory, primaryPort: port, mode: bootMode, budget: budget, host: &host,
			hostname: profile.hostname, other: profile.other,
			warmProbe:     phase == "checkout-restore" || readWake,
			readWake:      readWake,
			interruptWake: phase == "checkout-fail" || phase == probe.RetryPhase,
			retryInPlace:  phase == probe.RetryPhase,
			partialWrite:  profile.partialWrite && (phase == "checkout-interrupt" || phase == "checkout-recover"),
			suspend:       fault == suspendHost && generation == 1,
			loseAPI:       fault == loseAPI && generation == 1,
			route:         forward.Route{Service: service, Generation: generation},
			transport:     transport, addr: addr, wake: make(chan struct{}), accepted: make(chan struct{}), path: "/" + rand.Text() + "/",
			pending: make(chan struct{}, 2), ready: make(chan struct{}), results: make(chan int, 2),
		}
		if phase == "checkout-interrupt" {
			g.written = profile.initialValue
		}
		if g.mode == probe.SharedWake {
			g.idle = &idleProbe{held: make(chan struct{}), release: make(chan struct{})}
		}
		if mode == probe.SleepSeries && prior != nil {
			g.mode = probe.StopSeries
		}
		if phase != "" && prior != nil {
			g.previous = prior.written
			if profile.initialValue != "" {
				if phase == "checkout-recover" && g.previous != profile.initialValue {
					t.Fatal("did not recover the Docker write")
				}
				if phase == "checkout-wake" && g.previous == profile.initialValue {
					t.Fatal("guest never replaced the Docker value")
				}
			}
			if len(g.previous) != 32 {
				t.Fatal("missing previous checkout value")
			}
		}
		before, stop := context.WithTimeout(t.Context(), 3*time.Second)
		initial := g.get(before, g.hostname, g.path+strings.Repeat("0", 32))
		if phase == "checkout-retry" && g.get(before, firstHost, g.probePath()) != http.StatusBadGateway {
			stop()
			t.Fatal("stopped peer answered before retry")
		}
		stop()
		if initial != http.StatusBadGateway {
			t.Fatal("unpublished service answered", initial)
		}
		if profile.loss != nil && (phase == "checkout-restore" || phase == "checkout-wake") {
			g.loss = profile.loss
		}
		explicit := g.loss != nil && g.readWake
		if dir != "" {
			if explicit {
				g.replaceLauncher(t, prior, peer)
			} else {
				g.prepareLaunch(t, dir, saved, peer)
			}
			if g.mode == probe.Normal || (g.mode == probe.SharedWake && profile.disk != "") {
				g.inventory = &launchInventory{plan: profile.plan}
				if prior != nil {
					g.inventory.previous = prior.inventory
				}
			}
		}
		if probe.Shared(g.mode) {
			g.startPair(t, first)
			if probe.Retires(g.mode) {
				g.startPeer(t, peer, generation == 1)
			}
		}
		if phase == "checkout-wake" && checks.offerWake != nil {
			_, proxyPort, err := net.SplitHostPort(g.addr)
			if err != nil {
				t.Fatal(err)
			}
			// A client following the printed URL includes its port in Host.
			g.hostname = net.JoinHostPort(g.hostname, proxyPort)
			if profile.reserved != nil {
				g.idleProject = profile.plan.Project
			}
		}
		// The shared relay advances routes independently within one boot.
		demand := g.launch != nil && g.pair == nil
		var err error
		if explicit {
			// PrepareReplacement already activated this route.
			g.checkStarting(t)
		} else if demand {
			err = g.launch.gate.Arm(saved, port, g.route, g.serve)
		} else {
			err = port.Activate(g.route, g.serve)
		}
		if err != nil {
			t.Fatal(err)
		}
		if phase == "checkout-wake" && checks.offerWake != nil {
			g.wakePath = checks.offerWake(prior, g)
		}
		if mode == stopPending {
			g.stopPending(t)
		} else {
			if phase == "checkout-restore" {
				profile.disk, checkBackup = restoreCheckout(t, profile.disk)
			}
			if phase == "checkout-retry" {
				if len(prior.stalePaths) != 2 {
					t.Fatal("missing interrupted launch paths")
				}
				g.stalePaths = prior.stalePaths
			} else if g.warmProbe {
				g.stalePaths = []string{prior.path + prior.written}
			}
			if phase != "" {
				t.Log(phase)
			}
			runGuest(t, generation == 1 && g.mode != probe.SharedWake, profile.disk, phase, g)
			if g.mode == probe.SharedWake {
				g = g.replacement
			}
			if checkBackup != nil {
				checkBackup()
			}
			current := g.connection.Load()
			if prior != nil && (current.boot == prior.connection.Load().boot || prior.connection.Load().boot.Allows(relayRoute(prior.route))) {
				t.Fatal("stale boot")
			}
			prior = g
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		// Supervised launches drain the route in Process.Finish.
		if mode == stopPending {
			err = g.launch.gate.Drain(ctx)
		} else if !demand {
			err = port.Retire(ctx, g.route)
		}
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		code := g.get(ctx, g.hostname, g.path+strings.Repeat("0", 32))
		cancel()
		if code != http.StatusBadGateway {
			t.Fatal("unexpected offline status", code)
		}
		if checks.afterExit != nil {
			phase := recovery.Sleeping
			if i+1 == len(phases) {
				phase = recovery.Stopped
			}
			checks.afterExit(g, phase)
		}
		if g.launch != nil {
			if g.loss != nil && phase == "checkout-restore" {
				// The next boot must use the interrupted process's store.
				continue
			}
			if err := g.launch.store.Close(); err != nil {
				t.Fatal(err)
			}
			if probe.Retires(g.mode) {
				peer = g.pair.peer
				peer.Phase = recovery.Stopped
			}
			saved = g.launch.expected
			if phase == "checkout-fail" {
				saved = settleAfterExit(t, dir, saved, peer, fault == stopBeforeRetry)
				if fault == stopBeforeRetry {
					if saved.Phase != recovery.Stopped || len(g.stalePaths) != 2 {
						t.Fatal("expected manual stop and both earlier paths")
					}
					reopen(t, dir, saved, peer)
					stopped, cancel := context.WithTimeout(t.Context(), 3*time.Second)
					defer cancel()
					for _, path := range g.stalePaths {
						if code := g.get(stopped, g.hostname, path); code != http.StatusBadGateway {
							t.Fatal("stopped route answered", code)
						}
					}
					return
				}
			} else if i+1 < len(phases) && mode != stopPending {
				saved.Phase = recovery.Sleeping
			} else {
				saved.Phase = recovery.Stopped
				reopen(t, dir, saved, peer)
				return
			}
		}
	}
}

func (g *readiness) waitPending(t *testing.T, ctx context.Context) {
	t.Helper()
	count := 2
	if g.warmProbe {
		count = 1
	}
	for range count {
		select {
		case <-g.pending:
		case code := <-g.results:
			t.Fatalf("request failed during launch: %d", code)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	select {
	case code := <-g.results:
		t.Fatalf("response before readiness: %d", code)
	default:
	}
}

func checkIdleGap(t *testing.T, ctx context.Context, client *control.Client) {
	t.Helper()
	select {
	case <-time.After(6200 * time.Millisecond):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	status, err := client.Status(ctx)
	if err != nil || status.Running != 2 {
		t.Fatal("lost API during idle gap", status, err)
	}
}
