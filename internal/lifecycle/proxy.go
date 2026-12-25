package lifecycle

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// RegisterGateway publishes a bound listener. The caller must hold
// watch.lock until it has withdrawn the registration. A crash releases
// the gateway lock even when the numeric port survives on disk.
func RegisterGateway(base string, port int) (func() error, error) {
	ready := filepath.Join(base, "idle-gateway.lock")
	if state.Held(ready) {
		return nil, state.ErrLocked
	}
	path := filepath.Join(base, "idle-port")
	// Replace the previous port before taking the readiness lock. A new
	// watcher can hold the election lock for several polls without binding.
	if err := state.WritePrivate(path, port); err != nil {
		return nil, err
	}
	lock, err := state.TryLock(ready)
	if err != nil {
		return nil, errors.Join(err, os.Remove(path))
	}
	return sync.OnceValue(func() error {
		return errors.Join(lock.Release(), os.Remove(path))
	}), nil
}

func GatewayPort(base string) int {
	if !state.Held(filepath.Join(base, "watch.lock")) || !state.Held(filepath.Join(base, "idle-gateway.lock")) {
		return 0
	}
	return listenerPort(filepath.Join(base, "idle-port"))
}

func listenerPort(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}

// HostProxyUp keeps Caddy available until the host backend is explicitly selected.
func HostProxyUp(base, legacy string, port int) (proxy.Info, error) {
	err := proxy.WithLock(base, func() error {
		if err := LocalDocker(); err != nil {
			return err
		}
		if !proxy.UsesHost(base) {
			if _, err := os.Stat(proxy.CaddyfilePath(base)); err == nil {
				if running, _ := proxy.IsRunning(proxy.ContainerName()); running {
					return fmt.Errorf("run proxy down before switching to the host proxy")
				}
			}
		}
		return writeHostRoutes(base, legacy, port, false)
	})
	if err != nil {
		return proxy.Info{}, err
	}
	return proxy.Status(base)
}

func writeHostRoutes(base, legacy string, port int, dashboard bool) error {
	var routes []proxy.Route
	var err error
	if dashboard {
		routes, err = dashboardHostRoutes(base, legacy, port)
	} else {
		routes, err = proxyRoutes(base, legacy, "host")
	}
	if err != nil {
		return err
	}
	return proxy.SetHost(base, port, routes)
}

// ProxyUp starts the shared proxy on port, generating its Caddyfile from
// every manifest first (design.md D7 layer 3). The one function `proxy up`
// and the dashboard's proxy-up action both call (design.md D4).
func ProxyUp(newStateBase, legacyStateBase string, port int) (proxy.Info, error) {
	if proxy.UsesHost(newStateBase) {
		return HostProxyUp(newStateBase, legacyStateBase, port)
	}
	if err := LocalDocker(); err != nil {
		return proxy.Info{}, err
	}
	mode, err := proxy.Mode()
	if err != nil {
		return proxy.Info{}, err
	}
	err = proxy.WithLock(newStateBase, func() error {
		routes, err := proxyRoutes(newStateBase, legacyStateBase, mode)
		if err != nil {
			return err
		}
		if err := proxy.WriteCaddyfile(newStateBase, routes, mode, port); err != nil {
			return err
		}
		return proxy.Up(newStateBase, port, mode)
	})
	if err != nil {
		return proxy.Info{}, err
	}
	return proxy.Info{Name: proxy.ContainerName(), Running: true, Port: port}, nil
}

// ProxyDown stops the shared proxy.
func ProxyDown(base string) (proxy.Info, error) {
	if proxy.UsesHost(base) {
		err := proxy.WithLock(base, func() error { return proxy.StopHost(base) })
		return proxy.Info{Name: "stackfork-host"}, err
	}
	if err := LocalDocker(); err != nil {
		return proxy.Info{}, err
	}
	if err := proxy.Down(); err != nil {
		return proxy.Info{}, err
	}
	return proxy.Info{Name: proxy.ContainerName(), Running: false, Port: 0}, nil
}

// ProxyReload regenerates the Caddyfile from every manifest and asks the
// running proxy to pick it up, keeping whatever port is already configured
// (proxy.ReadPort) and network Mode the daemon needs.
func ProxyReload(newStateBase, legacyStateBase string) error {
	return proxyReload(newStateBase, legacyStateBase, false)
}

func proxyReload(newStateBase, legacyStateBase string, dashboard bool) error {
	if proxy.UsesHost(newStateBase) {
		return proxy.WithLock(newStateBase, func() error {
			if !proxy.HostRunning(newStateBase) {
				return fmt.Errorf("host proxy is down")
			}
			port, err := proxy.ReadPort(newStateBase)
			if err != nil {
				return err
			}
			if err := LocalDocker(); err != nil {
				return err
			}
			return writeHostRoutes(newStateBase, legacyStateBase, port, dashboard)
		})
	}
	if err := LocalDocker(); err != nil {
		return err
	}
	mode, err := proxy.Mode()
	if err != nil {
		return err
	}
	port, err := proxy.ReadPort(newStateBase)
	if err != nil {
		return err
	}
	return proxy.WithLock(newStateBase, func() error {
		routes, err := proxyRoutes(newStateBase, legacyStateBase, mode)
		if err != nil {
			return err
		}
		if err := proxy.WriteCaddyfile(newStateBase, routes, mode, port); err != nil {
			return err
		}
		return proxy.Reload(newStateBase)
	})
}

// ReloadProxyIfRunning is called after `up`/`down`/`route` change which
// instances are routable (task 9.2). Best effort: never fails the caller,
// only warns on stderr.
func ReloadProxyIfRunning(stderr io.Writer, newStateBase, legacyStateBase string) {
	reloadProxyIfRunning(stderr, newStateBase, legacyStateBase, false)
}

// ReloadDashboardProxyIfRunning publishes or withdraws a dashboard or idle
// listener. Unlike an explicit reload, this need not discover external starts.
func ReloadDashboardProxyIfRunning(stderr io.Writer, base, legacy string) {
	reloadProxyIfRunning(stderr, base, legacy, true)
}

func reloadProxyIfRunning(stderr io.Writer, newStateBase, legacyStateBase string, dashboard bool) {
	info, err := proxy.Status(newStateBase)
	if err != nil || !info.Running {
		return
	}
	if err := proxyReload(newStateBase, legacyStateBase, dashboard); err != nil {
		fmt.Fprintf(stderr, "warning: proxy reload failed: %s\n", err)
	}
}

// AllSleeping reports whether the host proxy can serve wake requests from
// saved state while the dashboard defers Docker checks.
func AllSleeping(base, legacy string) bool {
	if !proxy.UsesHost(base) {
		return false
	}
	dirs := InstanceDirs(base, legacy)
	sleepers := false
	var stoppedHosts []string
	for _, dir := range dirs {
		p, err := state.ReadIdle(dir)
		if err != nil || p.Pending || runs.Busy(dir) || state.Held(filepath.Join(dir, ".lock")) || state.Held(filepath.Join(dir, ".idle.lock")) {
			return false
		}
		m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
		if err != nil || m == nil || m.Project != filepath.Base(dir) || len(m.HostProcs)+len(m.Routes) > 0 {
			return false
		}
		if busy, err := IdleWorkActive(dir); err != nil || busy {
			return false
		}
		if p.Sleeping() && m.WantRunning && !m.Stopped {
			sleepers = true
			continue
		}
		if !m.Stopped || m.WantRunning || p.Reserved() {
			return false
		}
		if host, err := identity.BrowserHostname(m.Project, m.Hostname); err == nil && host != identity.ReservedHostname {
			stoppedHosts = append(stoppedHosts, host)
		}
	}
	if !sleepers || len(stoppedHosts) == 0 {
		return sleepers
	}

	// An explicit reload can discover an app started outside Stackfork.
	// Its direct route invalidates the saved stop for inventory purposes.
	// Only Docker can say whether the app is still running.
	port, err := proxy.ReadPort(base)
	if err != nil {
		return false
	}
	routes := proxy.AcknowledgedHostRoutes(base, port)
	for _, host := range stoppedHosts {
		if route, ok := routes[host]; ok && route.IdleProject == "" {
			return false
		}
	}
	return true
}

func dashboardHostRoutes(base, legacy string, port int) ([]proxy.Route, error) {
	// A direct route may have been discovered by an explicit reload even
	// though the manifest still says stopped. Recheck it before replacing it.
	current := proxy.AcknowledgedHostRoutes(base, port)
	if current == nil {
		return proxyRoutes(base, legacy, "host")
	}
	for host, route := range current {
		if host != identity.ReservedHostname && route.IdleProject == "" {
			return proxyRoutes(base, legacy, "host")
		}
	}
	return gatherProxyRoutes(base, legacy, "host", AllSleeping(base, legacy))
}

// proxyRoutes includes the optional CLI dashboard while its process owns
// the route. Releasing the lock before reload removes its registration.
func proxyRoutes(base, legacy, mode string) ([]proxy.Route, error) {
	return gatherProxyRoutes(base, legacy, mode, false)
}

func gatherProxyRoutes(base, legacy, mode string, deferStopped bool) ([]proxy.Route, error) {
	routes, err := gatherRoutes(base, legacy, mode, deferStopped)
	dir := filepath.Join(base, "dashboard")
	if err == nil && state.Held(filepath.Join(dir, "route.lock")) {
		if port := listenerPort(filepath.Join(dir, "route-port")); port != 0 {
			routes = append(routes, proxy.Route{Hostname: identity.ReservedHostname, Target: proxy.HostTarget(mode, port)})
		}
	}
	return routes, err
}

// IdleHostname returns the hostname the proxy can route through a
// registered idle gateway. A reservation alone does not authorize wake.
func IdleHostname(dir string, info *state.Manifest, idle state.Idle) string {
	if idle.Minutes <= 0 || !info.WantRunning || info.Stopped || info.Project != filepath.Base(dir) ||
		!identity.InstancePattern.MatchString(info.Project) || len(info.HostProcs)+len(info.Routes) != 0 {
		return ""
	}
	host, err := identity.BrowserHostname(info.Project, info.Hostname)
	if err != nil || host == identity.ReservedHostname {
		return ""
	}
	return host
}

// GatherRoutes builds the proxy's full route table from every manifest in
// both state directories (task 9.2: "all RUNNING instances' manifests (both
// state dirs)"). A manifest that fails to resolve to a route (invalid
// hostname, instance not running, no primary HTTP service, ...) is skipped
// rather than failing the whole generation - one broken instance must never
// take every other instance's routing down.
func GatherRoutes(newStateBase, legacyStateBase, mode string) ([]proxy.Route, error) {
	return gatherRoutes(newStateBase, legacyStateBase, mode, false)
}

func gatherRoutes(newStateBase, legacyStateBase, mode string, deferStopped bool) ([]proxy.Route, error) {
	var routes []proxy.Route
	gateway := GatewayPort(newStateBase)
	for _, dirPrefix := range []struct{ base, prefix string }{
		{newStateBase, identity.Prefix},
		{legacyStateBase, identity.LegacyPrefix},
	} {
		matches, err := state.Manifests(dirPrefix.base, dirPrefix.prefix)
		if err != nil {
			return nil, err
		}
		for _, m := range matches {
			info, err := state.ReadManifest(m)
			if err != nil || info == nil {
				continue
			}
			dir := filepath.Dir(m)
			idle, err := state.ReadIdle(dir)
			if err != nil {
				// Ignore partial fields. Only a running service confirmed
				// by Compose can supply a route without a valid policy.
				idle = state.Idle{}
			}
			hostname := IdleHostname(dir, info, idle)
			enrolled := gateway != 0 && hostname != ""
			if idle.Reserved() {
				if enrolled {
					routes = append(routes, proxy.Route{Hostname: hostname, Target: proxy.HostTarget(mode, gateway), IdleProject: info.Project})
				}
				continue
			}
			// Intent may have changed since the dashboard checked both roots.
			if deferStopped && err == nil && info.Project == filepath.Base(dir) &&
				info.Stopped && !info.WantRunning && len(info.HostProcs)+len(info.Routes) == 0 {
				continue
			}
			if route, ok := instanceRoute(info, dir, mode); ok {
				if enrolled {
					if port, err := IdlePort(dir, info); err == nil && route.Target == proxy.HostTarget(mode, port) {
						route.Target, route.IdleProject = proxy.HostTarget(mode, gateway), info.Project
					}
				}
				routes = append(routes, route)
			}
		}
	}
	return routes, nil
}

// routeWarnings is where route generation reports a knowledge file that
// cannot load.
var routeWarnings io.Writer = os.Stderr

// instanceRoute resolves one instance's manifest to a proxy Route through
// knowledge.ResolveEntry: a registered host-run route wins when present
// (task 9.3), else the recorded entry, else the primary HTTP service, on its
// currently published port, re-resolved via `docker compose ps` every time
// (task 9.2) so a random-port/legacy instance's route never goes stale.
// `none` and a recorded entry the stack lacks yield no route. Only a RUNNING instance yields a route. mode picks the
// target's address (proxy.HostTarget, design.md D7).
func instanceRoute(info *state.Manifest, instanceDir, mode string) (proxy.Route, bool) {
	hostname, err := identity.BrowserHostname(info.Project, info.Hostname)
	if err != nil {
		return proxy.Route{}, false
	}

	rows, running := instancePsRows(info.Project, info.Root, instanceDir)
	if !running {
		return proxy.Route{}, false
	}

	configPath := filepath.Join(instanceDir, "compose.json")
	configData, err := os.ReadFile(configPath)
	if err != nil {
		return proxy.Route{}, false
	}
	model, err := compose.DecodeJSON(configData)
	if err != nil {
		return proxy.Route{}, false
	}
	// A knowledge file that does not load counts as no entry (D6).
	k, kerr := knowledge.LoadForCheckout(info.Root)
	if kerr != nil {
		fmt.Fprintf(routeWarnings, "stackfork: warning: knowledge cannot be loaded: %s\n", kerr)
	}
	entry := knowledge.ResolveEntryFor(k, model, info)
	if !entry.OK {
		return proxy.Route{}, false
	}
	if entry.Source == knowledge.SourceHostRoute {
		return proxy.Route{Hostname: hostname, Target: proxy.HostTarget(mode, entry.Port)}, true
	}
	hostPort, ok := compose.PublishedHostPort(rows, entry.Service, entry.Port)
	if !ok {
		return proxy.Route{}, false
	}
	return proxy.Route{Hostname: hostname, Target: proxy.HostTarget(mode, hostPort)}, true
}

// instancePsRows runs `docker compose ps` for one instance's snapshot and
// reports whether any container in it is currently running. A missing
// snapshot or a docker error is reported as "not running" (skip, don't fail
// generation) since a gc-eligible or half-deleted instance must not break
// every other route.
func instancePsRows(project, root, instanceDir string) ([]compose.StatusRow, bool) {
	configPath := filepath.Join(instanceDir, "compose.json")
	if _, err := os.Stat(configPath); err != nil {
		return nil, false
	}
	cmd := exec.Command("docker", "compose", "-p", project, "--project-directory", root,
		"--env-file", os.DevNull, "-f", configPath, "--profile", "*", "ps", "--all", "--format", "json")
	cmd.Env = compose.DockerEnv(nil)
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, false
	}
	rows, err := compose.PublicStatus(out.String())
	if err != nil {
		return nil, false
	}
	for _, row := range rows {
		if strings.EqualFold(row.State, "running") {
			return rows, true
		}
	}
	return rows, false
}
