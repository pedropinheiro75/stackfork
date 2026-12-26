package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// ConfigureIdle is shared by the CLI and dashboard. A lease can only extend
// another job's protection. A manual start is required before changing a sleeper.
func ConfigureIdle(dir, op string, minutes int) error {
	lock, err := state.AcquireLock(filepath.Join(dir, ".lock"))
	if err != nil {
		return err
	}
	defer lock.Release()
	p, err := state.ReadIdle(dir)
	if err != nil {
		return err
	}
	if p.Reserved() {
		return errors.New("wake the environment first")
	}
	switch op {
	case "on", "active":
		if minutes < 1 || minutes > 10080 {
			return errors.New("choose 1 to 10080 minutes")
		}
		if op == "active" {
			p.Until = max(p.Until, time.Now().Add(time.Duration(minutes)*time.Minute).Unix())
		} else {
			m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
			if err != nil || m == nil || m.Project != filepath.Base(dir) {
				return errors.New("prepare the environment first")
			}
			if _, err := IdlePort(dir, m); err != nil {
				return err
			}
			if err := checkIdlePolicy(dir, m); err != nil {
				return err
			}
			p.Minutes = minutes
		}
	case "off":
		p.Minutes = 0
		p.Pinned = false
	case "pin", "unpin":
		p.Pinned = op == "pin"
	default:
		return errors.New("use on, off, pin, unpin or active")
	}
	return p.Save(dir)
}

func checkIdlePolicy(dir string, m *state.Manifest) error {
	data, err := os.ReadFile(filepath.Join(dir, "compose.json"))
	if err != nil {
		return err
	}
	var model map[string]any
	if err := json.Unmarshal(data, &model); err != nil {
		return errors.New("cannot check auto sleep requirements")
	}
	if err := compose.CheckIdlePolicy(model); err != nil {
		return err
	}
	return checkIdleServices(model, m, nil)
}

// IdleProbePath reports whether a GET or HEAD to this decoded URL path
// is a probe. These requests cannot wake a branch or extend its idle timer.
func IdleProbePath(path string) bool {
	switch strings.TrimSuffix(strings.ToLower(path), "/") {
	case "/health", "/healthz", "/ready", "/readyz", "/livez", "/metrics", "/favicon.ico":
		return true
	}
	return false
}

// IdlePort allows only an existing stable Compose mapping. Host processes
// cannot be restarted by an HTTP request.
func IdlePort(dir string, m *state.Manifest) (int, error) {
	port, _, err := IdleEntry(dir, m)
	return port, err
}

// IdleEntry resolves the gateway port and the optional recorded path together.
// A guessed entry has no recorded path.
func IdleEntry(dir string, m *state.Manifest) (port int, entryPath string, err error) {
	unsupported := errors.New("auto sleep needs a Compose HTTP entry with stable ports and no host apps")
	if len(m.Routes)+len(m.HostProcs) > 0 || len(m.Ports) == 0 {
		return 0, "", unsupported
	}
	data, err := os.ReadFile(filepath.Join(dir, "compose.json"))
	if err != nil {
		return 0, "", err
	}
	model, err := compose.DecodeJSON(data)
	if err != nil {
		return 0, "", unsupported
	}
	k, err := knowledge.LoadForCheckout(m.Root)
	if err != nil {
		return 0, "", unsupported
	}
	entry := knowledge.ResolveEntryFor(k, model, m)
	if !entry.OK || entry.HTTPS || entry.Service == "" {
		return 0, "", unsupported
	}
	for _, a := range m.Ports {
		if a.Service == entry.Service && a.Target == entry.Port && a.Host > 0 && a.Host <= 65535 {
			if k != nil && k.Entry != nil {
				entryPath = k.Entry.Path
			}
			return a.Host, entryPath, nil
		}
	}
	return 0, "", unsupported
}

// IdleAction separates a watcher check from requests to change Docker state.
type IdleAction string

const (
	IdleSleep   IdleAction = "sleep"
	IdleWake    IdleAction = "wake"
	IdleObserve IdleAction = "observe"
)

// ErrIdleChanged means the observed containers or snapshot no longer
// match the saved reservation. A URL wake cannot recreate them.
var ErrIdleChanged = errors.New("containers changed, start manually")

// ErrIdleStopping means a previous Compose stop may still be in progress.
var ErrIdleStopping = errors.New("environment is still stopping")

const idleTimeout = 75 * time.Second

// An orphaned Compose process can still be changing the containers. Only
// accept its intended result immediately. Give the old operation its full
// budget if the result conflicts or an older record has no target.
func idleSettled(dir string, p state.Idle, observed string) bool {
	if p.PendingTarget == observed {
		return true
	}
	fi, err := os.Stat(filepath.Join(dir, "idle.json"))
	if err != nil {
		return false
	}
	age := time.Since(fi.ModTime())
	if age < idleTimeout {
		return false
	}
	if observed == "exited" {
		return true
	}
	window := idleStopWindow(dir, p.Services)
	return window > 0 && age >= window
}

// Use the same window for the command and for recovery. Compose may
// stop dependents before their dependencies. Zero means the selection
// or its total grace period could not be verified.
func idleStopWindow(dir string, selected map[string]string) time.Duration {
	if len(selected) == 0 {
		return 0
	}
	model, _ := snapshotModel(dir).(map[string]any)
	services, _ := model["services"].(map[string]any)
	window := 15 * time.Second // Coordination overhead for the whole stack.
	for name := range selected {
		service, ok := services[name].(map[string]any)
		if !ok {
			return 0
		}
		grace := 10 * time.Second
		if raw, exists := service["stop_grace_period"]; exists {
			duration, _ := raw.(string)
			parsed, err := time.ParseDuration(duration)
			if err != nil || parsed < 0 {
				return 0
			}
			grace = parsed
		}
		if grace > math.MaxInt64-window {
			return 0
		}
		window += grace
	}
	return max(idleTimeout, window)
}

// IdlePendingUntil is when the pending sleep or wake in dir runs out of time.
// Until then its Compose command can still change the containers. The branch
// list and the check before a manual start wait for the same moment.
func IdlePendingUntil(dir string, m *state.Manifest, p state.Idle) (time.Time, error) {
	fi, err := os.Stat(filepath.Join(dir, "idle.json"))
	if err != nil {
		return time.Time{}, err
	}
	window := idleTimeout
	if p.PendingTarget != "running" {
		window = idleStopWindow(dir, p.Services)
		if window == 0 || p.Snapshot != m.ConfigSHA256 {
			// Without the original selection, allow the dashboard's full
			// operation budget before a manual override.
			window = 15 * time.Minute
		}
	}
	return fi.ModTime().Add(window), nil
}

// A successful manual start clears the reservation. An orphaned Compose
// stop can still undo that start, even with every service healthy now.
func checkManualStart(dir string, m *state.Manifest) error {
	p, err := state.ReadIdle(dir)
	if err != nil || !p.Pending || p.PendingTarget == "running" {
		return nil
	}
	until, err := IdlePendingUntil(dir, m, p)
	if err != nil {
		return err
	}
	if !time.Now().Before(until) {
		return nil
	}

	// Older reservations have only IDs. Compare the complete sorted
	// set even when Compose reports no running service.
	rows, _ := instancePsRows(m.Project, m.Root, dir)
	var exited []string
	for _, row := range rows {
		if row.State == "exited" && row.ID != "" {
			exited = append(exited, row.ID)
		}
	}
	slices.Sort(exited)
	if len(exited) == len(rows) && slices.Equal(exited, p.Containers) {
		return nil
	}
	return fmt.Errorf("%w after auto sleep. Wait for shutdown to finish, then try again", ErrIdleStopping)
}

// IdleTransition holds both locks through the Compose operation. The same
// validation applies on both sides, including after a dashboard restart.
func IdleTransition(parent context.Context, dir string, action IdleAction, last time.Time) error {
	ctx := parent
	if action == IdleSleep {
		// Keep the normal deadline through validation and inspection.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(parent, idleTimeout)
		defer cancel()
	}
	hold, err := runs.Hold(dir)
	if err != nil {
		return err
	}
	defer hold.Release()
	lock, err := state.TryLock(filepath.Join(dir, ".lock"))
	if err != nil {
		return err
	}
	defer lock.Release()
	gate, err := state.TryLock(filepath.Join(dir, ".idle.lock"))
	if err != nil {
		return err
	}
	defer gate.Release()
	p, err := state.ReadIdle(dir)
	if err != nil {
		return err
	}
	// The watcher may have seen a pending record before a manual action
	// cleared it. An observation must never turn into a new stop.
	switch action {
	case IdleObserve:
		if !p.Pending {
			return nil
		}
	case IdleSleep:
		if p.Reserved() {
			return errors.New("sleep state changed")
		}
	case IdleWake:
		if !p.Reserved() {
			return errors.New("sleep state changed")
		}
	default:
		return errors.New("unknown idle action")
	}
	busy, err := IdleWorkActive(dir)
	if err != nil {
		return err
	}
	if busy {
		if action == IdleWake {
			return errors.New("background work is using the sleeping environment")
		}
		return nil
	}
	if action == IdleSleep {
		if !p.Eligible(time.Now()) {
			return nil
		}
		for _, file := range []string{"idle.json", "manifest.json"} {
			fi, err := os.Stat(filepath.Join(dir, file))
			if err != nil {
				return err
			}
			if fi.ModTime().After(last) {
				last = fi.ModTime()
			}
		}
		if time.Since(last) < time.Duration(p.Minutes)*time.Minute {
			return nil
		}
	}
	m, err := state.ReadManifest(filepath.Join(dir, "manifest.json"))
	if err != nil || m == nil || !m.WantRunning || m.SeedPending {
		return errors.New("environment no longer eligible")
	}
	if _, err = LoadAndValidateManifest(dir, m.Root, m.Branch, filepath.Base(dir), "idle"); err != nil {
		return err
	}
	if err := validateInputs(filepath.Join(dir, "compose.json"), m); err != nil {
		return errors.New("prepared inputs changed, start manually")
	}
	// A new prepare can change the inputs of an enrolled environment.
	if err := checkIdlePolicy(dir, m); err != nil {
		return err
	}
	port, err := IdlePort(dir, m)
	if err != nil {
		return err
	}
	branch, err := exec.CommandContext(ctx, "git", "-C", m.Root, "symbolic-ref", "--short", "-q", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(branch)) != m.Branch {
		return errors.New("checkout branch changed")
	}
	if err = localDocker(ctx); err != nil {
		return err
	}
	docker := func(ctx context.Context, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Env = compose.DockerEnv(nil)
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("idle docker %s failed", args[0])
		}
		return strings.TrimSpace(string(out)), nil
	}
	base := []string{"compose", "-p", m.Project, "--project-directory", m.Root, "--env-file", os.DevNull, "-f", filepath.Join(dir, "compose.json"), "--profile", "*"}
	run := func(ctx context.Context, args ...string) (string, error) {
		return docker(ctx, append(base, args...)...)
	}
	raw, err := run(ctx, "ps", "--all", "--format", "json")
	if err != nil {
		return err
	}
	// Compose can print no lines or an empty array. PublicStatus also
	// skips non-object rows, so don't infer absence from its count.
	if action == IdleWake && p.Sleeping() && (raw == "" || raw == "[]") {
		ids, err := docker(ctx, "ps", "--all", "--filter", "label=com.docker.compose.project="+m.Project, "--quiet")
		if err == nil && ids == "" && ctx.Err() == nil {
			return ErrIdleChanged
		}
	}
	rows, err := compose.PublicStatus(raw)
	if err != nil || len(rows) == 0 {
		return errors.New("cannot verify containers")
	}
	var ids, services []string
	byService := make(map[string]string)
	for _, row := range rows {
		if row.ID == "" || row.Service == "" || strings.HasPrefix(row.Service, "-") || byService[row.Service] != "" || slices.Contains(ids, row.ID) || (action == IdleSleep && (row.State != "running" || row.Health != "" && row.Health != "healthy")) {
			return errors.New("requires healthy, unscaled services")
		}
		byService[row.Service] = row.ID
		ids = append(ids, row.ID)
		services = append(services, row.Service)
	}
	slices.Sort(ids)
	if p.Reserved() && (m.ConfigSHA256 != p.Snapshot || !slices.Equal(ids, p.Containers) || p.Services != nil && !maps.Equal(byService, p.Services)) {
		return ErrIdleChanged
	}
	if !idleSelection(dir, m, byService) {
		return errors.New("cannot verify the complete service set, start manually")
	}
	mapped := func(rows []compose.StatusRow) bool {
		found := false
		for _, a := range m.Ports {
			if a.Host == port {
				actual, ok := compose.PublishedHostPort(rows, a.Service, a.Target)
				found = ok && actual == port
			}
		}
		return found
	}
	if action == IdleSleep {
		if !mapped(rows) {
			return errors.New("entry port changed")
		}
		// Docker restarts 'always' containers on daemon start, even after stop.
		info, err := docker(ctx, append([]string{"inspect", "--format", `{{.HostConfig.RestartPolicy.Name}}|{{if .ExecIDs}}{{len .ExecIDs}}{{else}}0{{end}}|{{index .Config.Labels "com.docker.compose.oneoff"}}`}, ids...)...)
		if err != nil {
			return err
		}
		lines := strings.Split(info, "\n")
		if len(lines) != len(ids) {
			return errors.New("incomplete container inspection")
		}
		for _, line := range lines {
			if strings.HasPrefix(line, "always|") || !strings.HasSuffix(strings.ToLower(line), "|false") {
				return errors.New("one-off container or always restart policy")
			}
			if !strings.HasSuffix(strings.ToLower(line), "|0|false") {
				return nil // an exec (possibly a health probe) is active, retry next tick
			}
		}
		window := idleStopWindow(dir, byService)
		if window == 0 {
			return errors.New("cannot verify stop grace periods, stop the branch manually")
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// Only a long stop gets more time. Its final status check shares
		// that deadline, and the caller can still cancel both commands.
		stopCtx := ctx
		if window > idleTimeout {
			var cancel context.CancelFunc
			stopCtx, cancel = context.WithTimeout(parent, window)
			defer cancel()
		}
		p.Snapshot = m.ConfigSHA256
		p.Containers, p.Services, p.Pending = ids, byService, true
		p.PendingTarget = "exited"
		if err = p.Save(dir); err != nil {
			return err
		}
		_, stopErr := run(stopCtx, append([]string{"stop"}, services...)...)
		raw, err := run(stopCtx, "ps", "--all", "--format", "json")
		if err != nil {
			return errors.Join(stopErr, err)
		}
		after, err := compose.PublicStatus(raw)
		if err != nil {
			return errors.Join(stopErr, err)
		}
		return errors.Join(stopErr, reconcileStop(dir, p, after))
	}
	// Older reservations kept only container IDs. Use the service names
	// just verified against those IDs and the prepared selection.
	p.Services = byService
	if action == IdleObserve {
		// Either the stop or the wake could have finished before the
		// watcher exited. Only settle a complete, matching set.
		if sameState(rows, byService, "running") {
			if !mapped(rows) {
				return errors.New("entry port changed")
			}
			if !idleSettled(dir, p, "running") {
				return nil
			}
			// A previous dashboard may have exited between Compose
			// reporting running and the app opening its entry port.
			if p.PendingTarget == "running" && !checkIdlePort(ctx, port) {
				return errors.New("entry port not ready after interrupted wake")
			}
			return p.Awake(dir)
		}
		if !sameState(rows, byService, "exited") {
			return errors.New("idle transition incomplete, check the services")
		}
		if !idleSettled(dir, p, "exited") {
			return nil
		}
		p.Pending = false
		return p.Save(dir)
	}
	// A visit must not replace a pending stop with a start while the old
	// containers can still exit. Even a failed start would change the target.
	if p.Pending && !sameState(rows, byService, "exited") && !idleSettled(dir, p, "running") {
		return ErrIdleStopping
	}
	for _, label := range []string{identity.LabelRoot, identity.LegacyLabelRoot} {
		active, err := docker(ctx, "ps", "--filter", "label="+label+"="+m.Root, "--format", `{{.Label "com.docker.compose.project"}}`)
		if err != nil {
			return err
		}
		for _, project := range strings.Fields(active) {
			if project != m.Project {
				return errors.New("another branch is running")
			}
		}
	}
	if p.Pending && p.PendingTarget == "running" && sameState(rows, byService, "running") {
		if !mapped(rows) {
			return errors.New("entry port changed")
		}
		return finishIdleWake(ctx, dir, p, port)
	}
	p.Pending = true
	p.PendingTarget = "running"
	if err := p.Save(dir); err != nil {
		return err
	}
	if _, err = run(ctx, append([]string{"start", "--wait", "--wait-timeout", "60"}, services...)...); err != nil {
		return err
	}
	raw, err = run(ctx, "ps", "--all", "--format", "json")
	if err != nil {
		return err
	}
	up, err := compose.PublicStatus(raw)
	if err != nil || !sameState(up, byService, "running") {
		return errors.New("incomplete wake, check the services and start manually")
	}
	if !mapped(up) {
		return errors.New("entry port missing after start")
	}
	return finishIdleWake(ctx, dir, p, port)
}

func checkIdlePort(ctx context.Context, port int) bool {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	dialer := net.Dialer{Timeout: time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", addr)
	return err == nil && idlePortReady(ctx, conn)
}

func finishIdleWake(ctx context.Context, dir string, p state.Idle, port int) error {
	for {
		if checkIdlePort(ctx, port) {
			return p.Awake(dir)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Docker can accept a connection on the host and immediately close it
// while the app is still starting. Wait for an early close without
// sending a request, since even a GET can change application data.
func idlePortReady(ctx context.Context, conn net.Conn) bool {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if err := conn.SetReadDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		return false
	}
	var b [1]byte
	n, err := conn.Read(b[:])
	return ctx.Err() == nil && (n > 0 || errors.Is(err, os.ErrDeadlineExceeded))
}

// HoldWork protects overlapping CLI commands without serializing them.
// The kernel drops a dead process's lock, so a crash cannot pin a stack.
func HoldWork(dir string) (func(), error) { return holdWork(dir, false) }

// HoldVolumeCopy excludes one-off work on either side of a named copy.
// A confirmed sleeper can participate without waking.
func HoldVolumeCopy(dir string) (func(), error) { return holdWork(dir, true) }

func holdWork(dir string, copying bool) (func(), error) {
	// Reject a conflicting command before it can wait on the idle gate.
	// Ordinary commands can still work alongside each other.
	acquire := state.TrySharedLock
	if copying {
		acquire = state.TryLock
	}
	lock, err := acquire(filepath.Join(dir, ".clone.lock"))
	if errors.Is(err, state.ErrLocked) {
		return nil, fmt.Errorf("instance %q is busy with a volume copy or one-off command: %w", filepath.Base(dir), err)
	}
	if err != nil {
		return nil, err
	}
	release, err := holdIdleWork(dir, copying)
	if err != nil {
		lock.Release()
		return nil, err
	}
	return func() { release(); lock.Release() }, nil
}

func holdIdleWork(dir string, copying bool) (func(), error) {
	path := filepath.Join(dir, ".idle.lock")
	if copying {
		// Older commands register under this gate without taking .clone.lock.
		// Check for existing leases and keep the gate through the copy so
		// a later command cannot register between the check and extraction.
		gate, err := state.TryLock(path)
		if errors.Is(err, state.ErrLocked) {
			return nil, fmt.Errorf("instance %q is busy registering work: %w", filepath.Base(dir), err)
		}
		if err != nil {
			return nil, err
		}
		if err := checkCopyActivity(dir); err != nil {
			gate.Release()
			return nil, err
		}
		return func() { gate.Release() }, nil
	}

	gate, err := state.AcquireLock(path)
	if err != nil {
		return nil, err
	}
	defer gate.Release()
	if p, err := state.ReadIdle(dir); err != nil || p.Reserved() {
		return nil, errors.New("check idle state and wake the environment first")
	}
	f, err := os.CreateTemp(dir, ".active-*")
	if err != nil {
		return nil, err
	}
	f.Close()
	l, err := state.AcquireLock(f.Name())
	if err != nil {
		os.Remove(f.Name())
		return nil, err
	}
	return func() { l.Release(); os.Remove(f.Name()) }, nil
}

func checkCopyActivity(dir string) error {
	p, err := state.ReadIdle(dir)
	if err != nil {
		return err
	}
	if p.Pending {
		return fmt.Errorf("instance %q has a pending sleep or wake. Wait for recovery before copying", filepath.Base(dir))
	}
	busy, err := IdleWorkActive(dir)
	if err != nil {
		return err
	}
	if busy {
		return fmt.Errorf("instance %q is busy with a one-off command: %w", filepath.Base(dir), state.ErrLocked)
	}
	return nil
}

// IdleWorkActive reports one-off work protected from automatic sleep.
// Such work uses a separate lease and never changes the stack's intent.
func IdleWorkActive(dir string) (bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), ".active-") {
			continue
		}
		if !entry.Type().IsRegular() {
			return false, errors.New("unexpected activity lease type")
		}
		held, err := state.CheckHeld(filepath.Join(dir, entry.Name()))
		if err != nil || held {
			return held, err
		}
	}
	return false, nil
}
