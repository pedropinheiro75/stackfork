// doctor.go implements `stackfork doctor` (task 9.6, design.md D7 layer 3):
// checks the local environment the proxy and the rest of the tool depend on,
// printing each with a fix hint. Exits non-zero only when a check fails
// outright (an unavailable optional piece, such as Docker itself, warns
// instead).
package cli

import (
	"context"
	"fmt"
	"io"
	"math/rand"
	"net"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dockerdisk"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

type doctorCheck struct {
	name, status, message, hint string
}

func cmdDoctor(stdout io.Writer, subArgs []string, newStateBase string) (int, error) {
	if len(subArgs) == 1 && subArgs[0] == "--free-space" {
		report, err := dockerdisk.Free(context.Background(), nil)
		for _, f := range report {
			fmt.Fprintln(stdout, f.Text)
		}
		if err != nil {
			return 1, err
		}
		subArgs = nil
	}
	if len(subArgs) > 0 {
		return 2, fmt.Errorf("usage: stackfork doctor [--free-space]")
	}
	var checks []doctorCheck
	add := func(name string, status, message, hint string) {
		checks = append(checks, doctorCheck{name, status, message, hint})
	}

	{
		status, message, hint := checkDockerContext()
		add("docker context", status, message, hint)
	}
	{
		status, message, hint := checkComposeVersion()
		add("compose --no-env-resolution", status, message, hint)
	}
	{
		status, message, hint := checkLocalhostResolution()
		add("*.localhost resolution", status, message, hint)
	}
	{
		status, message, hint := checkProxyPort(newStateBase)
		add("proxy port", status, message, hint)
	}
	{
		status, message, hint := checkProxyRunning(newStateBase)
		add("proxy running", status, message, hint)
	}
	{
		if orphans := orphanedHostApps(newStateBase); len(orphans) > 0 {
			add("host apps", "warn", strings.Join(orphans, "; "),
				"it may be the old app or another program; stop the process on that port (macOS/Linux: lsof -i :PORT; Windows: netstat -ano | findstr :PORT), then stackfork host start")
		} else {
			add("host apps", "ok", "no orphaned host apps", "")
		}
	}
	if dockerAvailable() {
		status, message, hint := checkDockerDisk()
		add("docker disk", status, message, hint)
	}
	mode := ""
	if dockerAvailable() {
		status, message, hint, m := checkProxyNetworkMode()
		add("proxy network mode", status, message, hint)
		mode = m
	} else {
		add("proxy network mode", "warn", "Docker daemon not reachable; skipped",
			"start Docker (or select a reachable context) to run this check")
	}
	switch {
	case mode == "host":
		add("host.docker.internal", "ok", "not used in host network mode (routes go straight to 127.0.0.1)", "")
	case dockerAvailable():
		status, message, hint := checkHostDockerInternal()
		add("host.docker.internal", status, message, hint)
	default:
		add("host.docker.internal", "warn", "Docker daemon not reachable; skipped",
			"start Docker (or select a reachable context) to run this check")
	}

	failed := false
	for _, c := range checks {
		line := fmt.Sprintf("[%s] %s: %s", c.status, c.name, c.message)
		if c.hint != "" {
			line += " (fix: " + c.hint + ")"
		}
		fmt.Fprintln(stdout, line)
		if c.status == "fail" {
			failed = true
		}
	}
	if failed {
		return 1, nil
	}
	return 0, nil
}

// orphanedHostApps lists host apps whose supervisor is dead while the
// recorded port still answers. A dead entry with a closed port is a normal
// exited row, not an orphan.
func orphanedHostApps(newStateBase string) []string {
	paths, _ := state.Manifests(newStateBase, identity.Prefix)
	var out []string
	for _, p := range paths {
		m, err := state.ReadManifest(p)
		if err != nil || m == nil {
			continue
		}
		project := filepath.Base(filepath.Dir(p))
		names := make([]string, 0, len(m.HostProcs))
		for n := range m.HostProcs {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			hp := m.HostProcs[n]
			if hp.Port > 0 && !state.HostAlive(hp) && portAnswers(hp.Port) {
				out = append(out, fmt.Sprintf("%s %s: supervisor gone, something answers on port %d", project, n, hp.Port))
			}
		}
	}
	return out
}

// portAnswers dials the port instead of binding it, so doctor never takes a port.
func portAnswers(port int) bool {
	c, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 300*time.Millisecond)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

func dockerAvailable() bool {
	if _, err := exec.LookPath("docker"); err != nil {
		return false
	}
	return exec.Command("docker", "info").Run() == nil
}

// checkDockerDisk warns before Docker's disk (the VM's, on macOS) fills up:
// a full disk shows up later as an unrelated ENOSPC in a bun/npm install.
func checkDockerDisk() (status, message, hint string) {
	u, err := dockerdisk.Measure(context.Background())
	if err != nil {
		return "warn", "could not measure: " + err.Error(), ""
	}
	if u.Full() {
		return "warn", u.String(), "run `stackfork doctor --free-space` (build cache, dangling images, unused anonymous volumes), then `stackfork prune --stopped` to see what old instances hold"
	}
	return "ok", u.String(), ""
}

func checkDockerContext() (status, message, hint string) {
	if err := lifecycle.LocalDocker(); err != nil {
		return "fail", err.Error(), "select a local Docker context, e.g. `docker context use default`"
	}
	return "ok", "a local Docker context is selected", ""
}

// checkComposeVersion checks the --no-env-resolution flag Render depends on
// exists (task 9.6) by asking Compose's own --help rather than parsing a
// version number against a hand-maintained threshold.
func checkComposeVersion() (status, message, hint string) {
	out, err := exec.Command("docker", "compose", "config", "--help").CombinedOutput()
	if err != nil {
		return "warn", "could not run `docker compose config --help`", "install Docker Compose v2"
	}
	text := string(out)
	if !strings.Contains(text, "no-env-resolution") {
		return "fail", "installed Compose does not support --no-env-resolution", "upgrade Docker Compose to v2.24 or newer"
	}
	return "ok", "docker compose config supports --no-env-resolution", ""
}

// checkLocalhostResolution probes a random label (task 9.6: "net.LookupHost
// on a random x-<rand>.localhost") so a stale DNS cache entry for a specific
// name already used before can't mask the check.
func checkLocalhostResolution() (status, message, hint string) {
	name := fmt.Sprintf("x-%d.localhost", rand.Int63())
	ips, err := net.LookupHost(name)
	if err != nil {
		return "fail", fmt.Sprintf("%s did not resolve: %s", name, err),
			"add `127.0.0.1 <hostname>.localhost` lines to " + hostsFile() + ", or configure a resolver for *.localhost"
	}
	for _, ip := range ips {
		if ip == "127.0.0.1" || ip == "::1" {
			return "ok", fmt.Sprintf("%s resolves to loopback", name), ""
		}
	}
	return "fail", fmt.Sprintf("%s resolved to %v, not loopback", name, ips),
		"check " + hostsFile() + " and your resolver config for a stray *.localhost override"
}

func hostsFile() string {
	if runtime.GOOS == "windows" {
		return `C:\Windows\System32\drivers\etc\hosts`
	}
	return "/etc/hosts"
}

// checkProxyPort never binds the port itself (task 9.6/safety: this machine
// runs real stacks, possibly already on 80) - it only dials it, and only
// flags a problem when something other than stackfork-proxy answers.
func checkProxyPort(newStateBase string) (status, message, hint string) {
	port, err := proxy.ReadPort(newStateBase)
	if err != nil {
		return "warn", fmt.Sprintf("could not read the configured proxy port: %s", err), ""
	}
	conn, dialErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 300*time.Millisecond)
	if dialErr != nil {
		return "ok", fmt.Sprintf("port %d is free", port), ""
	}
	conn.Close()

	info, _ := proxy.Status(newStateBase)
	name, running := info.Name, info.Running
	if running {
		return "ok", fmt.Sprintf("port %d is held by %s", port, name), ""
	}
	return "warn", fmt.Sprintf("port %d is already in use by something other than %s", port, name),
		fmt.Sprintf("free port %d, or run `stackfork proxy up --port N` with a different one", port)
}

// checkProxyRunning warns when routes exist but the proxy container is down
// (e.g. it stayed Exited after Docker restarted).
func checkProxyRunning(newStateBase string) (status, message, hint string) {
	info, _ := proxy.Status(newStateBase)
	running := info.Running
	if running {
		return "ok", "the proxy is running", ""
	}
	if proxy.DownHint(newStateBase, false) != "" {
		return "warn", "routes exist but the proxy is down; portless URLs refuse to connect", "run `stackfork proxy up`"
	}
	return "ok", "the proxy is not running (no routes configured)", ""
}

// checkProxyNetworkMode reports which network mode proxy.Mode() picked for
// this Docker daemon (design.md D7): "bridge" (Docker Desktop, OrbStack,
// similar VM-based engines - routes through host.docker.internal) or "host"
// (a genuine native Linux dockerd - routes straight to 127.0.0.1, since
// host-gateway there is just the bridge's own IP and can't reach a
// 127.0.0.1-bound port). Always "ok": Mode() never refuses, it only picks.
func checkProxyNetworkMode() (status, message, hint, mode string) {
	m, err := proxy.Mode()
	if err != nil {
		return "warn", fmt.Sprintf("could not determine: %s", err), "", ""
	}
	return "ok", fmt.Sprintf("%s (see `stackfork proxy up`'s container for how it's applied)", m), "", m
}

// checkHostDockerInternal runs a throwaway, --rm alpine container (task
// 9.6/safety: "only against a throwaway alpine container that is removed")
// with a short timeout, mirroring the --add-host the real proxy container
// gets on Linux.
func checkHostDockerInternal() (status, message, hint string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm",
		"--add-host", "host.docker.internal:host-gateway",
		"alpine:3.20", "ping", "-c", "1", "-W", "2", "host.docker.internal")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "fail", fmt.Sprintf("host.docker.internal unreachable from a container: %s", strings.TrimSpace(string(out))),
			"on Linux this needs Docker >=20.10 for --add-host host-gateway; on macOS/Windows check Docker Desktop/OrbStack is running"
	}
	return "ok", "host.docker.internal reachable from a container", ""
}
