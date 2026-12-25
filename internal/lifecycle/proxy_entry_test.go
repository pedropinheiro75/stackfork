package lifecycle

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

const entryRouteModel = `{"services":{
 "web":{"ports":[{"target":3000,"published":"3000"}]},
 "nginx":{"ports":[{"target":80,"published":"8000"}]}}}`

const entryRoutePS = `{"ID":"a","Name":"web-1","Service":"web","State":"running","Health":"","Publishers":[{"Protocol":"tcp","PublishedPort":43000,"TargetPort":3000}]}
{"ID":"b","Name":"nginx-1","Service":"nginx","State":"running","Health":"","Publishers":[{"Protocol":"tcp","PublishedPort":48000,"TargetPort":80}]}
`

// routeHostProcs are the host apps routeForRaw records (a test sets and clears it).
var routeHostProcs map[string]state.HostProc

// routeFor builds one instance (manifest, snapshot, optional knowledge) with a
// fake docker that reports both services running, and returns the target the
// proxy would route its hostname to ("" for no route).
func routeFor(t *testing.T, k *knowledge.Knowledge, routes map[string]int) string {
	t.Helper()
	return routeForRaw(t, k, routes, "")
}

// routeForRaw is routeFor with raw, when set, as the knowledge.json bytes.
func routeForRaw(t *testing.T, k *knowledge.Knowledge, routes map[string]int, raw string) string {
	t.Helper()
	bin := t.TempDir()
	script := "#!/bin/sh\nprintf '%s' '" + entryRoutePS + "'\n"
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), script)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	base := t.TempDir()
	root := t.TempDir()
	if k != nil {
		if err := k.Save(filepath.Join(root, ".stackfork", "knowledge.json")); err != nil {
			t.Fatal(err)
		}
	}
	if raw != "" {
		if err := os.MkdirAll(filepath.Join(root, ".stackfork"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".stackfork", "knowledge.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(base, "sf-acme-web-1f")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(entryRouteModel), 0o600); err != nil {
		t.Fatal(err)
	}
	m := state.Manifest{Project: "sf-acme-web-1f", Root: root, Branch: "main", Routes: routes, HostProcs: routeHostProcs}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	got, err := GatherRoutes(base, t.TempDir(), "bridge")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 {
		return ""
	}
	if len(got) != 1 || got[0].Hostname != "acme-web-1f.localhost" {
		t.Fatalf("%+v", got)
	}
	return got[0].Target
}

// entry-links task 4.1: the proxy obeys the resolver for each source.
func TestGatherRoutesFollowsEntry(t *testing.T) {
	cases := map[string]struct {
		k      *knowledge.Knowledge
		routes map[string]int
		suffix string // the host port the route ends in; "" = no route
	}{
		"guessed, no knowledge": {nil, nil, ":48000"}, // 80 outranks 3000
		"recorded":              {&knowledge.Knowledge{Entry: &knowledge.Entry{Service: "web", Port: 3000}}, nil, ":43000"},
		"recorded missing":      {&knowledge.Knowledge{Entry: &knowledge.Entry{Service: "caddy", Port: 80}}, nil, ""},
		"none":                  {&knowledge.Knowledge{Entry: &knowledge.Entry{None: true}}, nil, ""},
		"proposed":              {&knowledge.Knowledge{Entry: &knowledge.Entry{Service: "web", Port: 3000, Proposed: true}}, nil, ":48000"},
		"host route":            {&knowledge.Knowledge{Entry: &knowledge.Entry{Service: "web", Port: 3000}}, map[string]int{"app": 41000}, ":41000"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := routeFor(t, tc.k, tc.routes)
			if tc.suffix == "" && got != "" || !strings.HasSuffix(got, tc.suffix) || (tc.suffix != "" && got == "") {
				t.Fatalf("target %q, want suffix %q", got, tc.suffix)
			}
		})
	}
}

// A knowledge file that cannot load counts as no entry, and the proxy says so.
func TestInstanceRouteLogsBrokenKnowledge(t *testing.T) {
	var buf strings.Builder
	old := routeWarnings
	routeWarnings = &buf
	defer func() { routeWarnings = old }()
	routeForRaw(t, nil, nil, "{nope")
	if !strings.Contains(buf.String(), "knowledge cannot be loaded") {
		t.Fatalf("log %q", buf.String())
	}
}

// With several host apps the proxy routes the hostname to the frontend, the
// same app the App chip and Open App choose.
func TestGatherRoutesPicksTheFrontendHostApp(t *testing.T) {
	routeHostProcs = map[string]state.HostProc{
		"api": {Cmdline: []string{"stackfork", "host", "--supervise", "api", "--", "node", "--import=tsx", "src/app.ts"}},
		"app": {Cmdline: []string{"stackfork", "host", "--supervise", "app", "--", "node", "/r/node_modules/vite/bin/vite.js", "--host", "0.0.0.0"}},
	}
	t.Cleanup(func() { routeHostProcs = nil })
	got := routeFor(t, nil, map[string]int{"api": 27882, "app": 28605})
	if !strings.HasSuffix(got, ":28605") {
		t.Errorf("target %q, want the frontend on 28605", got)
	}
}

// The peer was stopped manually. Pretend it was then started outside
// Stackfork so a Compose lookup is visible both on disk and in the routes.
func TestDashboardHostRoutes(t *testing.T) {
	for _, name := range []string{"sleep", "withdraw", "explicit", "direct", "unacknowledged", "unknown", "busy", "pending", "host app", "running", "no sleeper"} {
		t.Run(name, func(t *testing.T) {
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			base, legacy, bin := t.TempDir(), t.TempDir(), t.TempDir()
			mkdir := func(base, name string) string {
				t.Helper()
				dir, err := state.Dir(base, name)
				check(err)
				return dir
			}
			lock := func(dir, name string) {
				t.Helper()
				l, err := state.AcquireLock(filepath.Join(dir, name))
				check(err)
				t.Cleanup(func() { check(l.Release()) })
			}
			called := filepath.Join(bin, "called")
			t.Setenv("ROUTE_LOG", called)
			testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\necho \"$3\" >> \"$ROUTE_LOG\"\nprintf '%s' '"+entryRoutePS+"'\n")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			host := mkdir(base, "proxy")
			lock(host, "host.lock")
			table := []proxy.Route{{Hostname: "stackfork.localhost", Target: "127.0.0.1:51001"}}
			if name == "direct" {
				table = append(table, proxy.Route{Hostname: "peer.localhost", Target: "127.0.0.1:47000"})
			}
			check(state.WritePrivate(filepath.Join(host, "host.json"), map[string]any{"Generation": "current", "Port": proxy.DefaultPort, "Routes": table}))
			if name != "unacknowledged" {
				check(state.WritePrivate(filepath.Join(host, "host-ready"), "current"))
			}
			lock(base, "watch.lock")
			if name != "withdraw" {
				release, err := RegisterGateway(base, 51002)
				check(err)
				t.Cleanup(func() { check(release()) })
			}
			if name != "no sleeper" {
				site := mkdir(base, "sf-site")
				check(state.WritePrivate(filepath.Join(site, "manifest.json"), state.Manifest{Project: "sf-site", WantRunning: true}))
				check((state.Idle{Minutes: 1, Containers: []string{"abc"}, Pending: name == "pending"}).Save(site))
			}
			peer := mkdir(legacy, "idv-peer")
			m := state.Manifest{Project: "idv-peer", Root: t.TempDir(), Stopped: true}
			switch name {
			case "unknown":
				m.Stopped = false
			case "busy":
				lock(peer, ".lock")
			case "host app":
				m.HostProcs = map[string]state.HostProc{"app": {}}
			case "running":
				m.Stopped = false
				m.WantRunning = true
			}
			check(state.WritePrivate(filepath.Join(peer, "manifest.json"), m))
			check(os.WriteFile(filepath.Join(peer, "compose.json"), []byte(entryRouteModel), 0600))
			var routes []proxy.Route
			var err error
			if name == "explicit" {
				routes, err = proxyRoutes(base, legacy, "host")
			} else {
				routes, err = dashboardHostRoutes(base, legacy, proxy.DefaultPort)
			}
			check(err)
			want := []proxy.Route{}
			if name != "withdraw" && name != "no sleeper" {
				want = append(want, proxy.Route{Hostname: "site.localhost", Target: "127.0.0.1:51002", IdleProject: "sf-site"})
			}
			got, err := os.ReadFile(called)
			if name == "sleep" || name == "withdraw" {
				if !os.IsNotExist(err) {
					t.Fatalf("queried stopped peer: %s %v", got, err)
				}
			} else {
				if err != nil || strings.TrimSpace(string(got)) != "idv-peer" {
					t.Fatalf("missing peer lookup: %s %v", got, err)
				}
				want = append(want, proxy.Route{Hostname: "peer.localhost", Target: "127.0.0.1:48000"})
			}
			if !slices.Equal(routes, want) {
				t.Fatalf("routes %+v, want %+v", routes, want)
			}
		})
	}
}
