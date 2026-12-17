package lifecycle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	if p.Sleeping() {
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
			if err := checkRestartPolicy(dir); err != nil {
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

func checkRestartPolicy(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, "compose.json"))
	if err != nil {
		return err
	}
	var model struct {
		Services map[string]struct{ Restart string }
	}
	if json.Unmarshal(data, &model) != nil {
		return errors.New("cannot check restart policy")
	}
	for _, svc := range model.Services {
		if svc.Restart == "always" {
			return errors.New("auto sleep needs a restart policy other than always")
		}
	}
	return nil
}

// IdlePort allows only an existing stable Compose mapping. Host processes
// cannot be restarted by an HTTP request.
func IdlePort(dir string, m *state.Manifest) (int, error) {
	unsupported := errors.New("auto sleep needs a Compose HTTP entry with stable ports and no host apps")
	if len(m.Routes)+len(m.HostProcs) > 0 || len(m.Ports) == 0 {
		return 0, unsupported
	}
	data, err := os.ReadFile(filepath.Join(dir, "compose.json"))
	if err != nil {
		return 0, err
	}
	model, err := compose.DecodeJSON(data)
	if err != nil {
		return 0, unsupported
	}
	k, err := knowledge.LoadForCheckout(m.Root)
	if err != nil {
		return 0, unsupported
	}
	entry := knowledge.ResolveEntryFor(k, model, m)
	if !entry.OK || entry.HTTPS || entry.Service == "" {
		return 0, unsupported
	}
	for _, a := range m.Ports {
		if a.Service == entry.Service && a.Target == entry.Port && a.Host > 0 && a.Host <= 65535 {
			return a.Host, nil
		}
	}
	return 0, unsupported
}

// IdleTransition holds both locks through the Compose operation. The same
// validation applies on both sides, including after a dashboard restart.
func IdleTransition(ctx context.Context, dir string, wake bool, last time.Time) error {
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
	if wake != p.Sleeping() {
		return errors.New("sleep state changed")
	}
	busy, err := busyWork(dir)
	if err != nil {
		return err
	}
	if busy {
		if wake {
			return errors.New("background work is using the sleeping environment")
		}
		return nil
	}
	if !wake {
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
	docker := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "docker", args...)
		cmd.Env = compose.DockerEnv(nil)
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("idle docker %s failed", args[0])
		}
		return strings.TrimSpace(string(out)), nil
	}
	base := []string{"compose", "-p", m.Project, "--project-directory", m.Root, "--env-file", os.DevNull, "-f", filepath.Join(dir, "compose.json"), "--profile", "*"}
	run := func(args ...string) (string, error) { return docker(append(base, args...)...) }
	raw, err := run("ps", "--all", "--format", "json")
	if err != nil {
		return err
	}
	rows, err := compose.PublicStatus(raw)
	if err != nil || len(rows) == 0 {
		return errors.New("cannot verify containers")
	}
	var ids, services []string
	for _, row := range rows {
		if row.ID == "" || row.Service == "" || strings.HasPrefix(row.Service, "-") || slices.Contains(services, row.Service) || (!wake && (row.State != "running" || row.Health != "" && row.Health != "healthy")) {
			return errors.New("requires healthy, unscaled services")
		}
		ids = append(ids, row.ID)
		services = append(services, row.Service)
	}
	slices.Sort(ids)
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
	if !wake {
		if !mapped(rows) {
			return errors.New("entry port changed")
		}
		// Docker restarts 'always' containers on daemon start, even after stop.
		info, err := docker(append([]string{"inspect", "--format", `{{.HostConfig.RestartPolicy.Name}}|{{if .ExecIDs}}{{len .ExecIDs}}{{else}}0{{end}}|{{index .Config.Labels "com.docker.compose.oneoff"}}`}, ids...)...)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(info, "\n") {
			if strings.HasPrefix(line, "always|") || !strings.HasSuffix(strings.ToLower(line), "|false") {
				return errors.New("one-off container or always restart policy")
			}
			if !strings.HasSuffix(strings.ToLower(line), "|0|false") {
				return nil // an exec (possibly a health probe) is active, retry next tick
			}
		}
		p.Snapshot = m.ConfigSHA256
		p.Containers = ids
		if err = p.Save(dir); err != nil {
			return err
		}
		_, err = run(append([]string{"stop"}, services...)...)
		return err // even a partial stop needs recovery, never a blind resume
	}
	if m.ConfigSHA256 != p.Snapshot || !slices.Equal(ids, p.Containers) {
		return errors.New("containers changed, start manually")
	}
	for _, label := range []string{identity.LabelRoot, identity.LegacyLabelRoot} {
		active, err := docker("ps", "--filter", "label="+label+"="+m.Root, "--format", `{{.Label "com.docker.compose.project"}}`)
		if err != nil {
			return err
		}
		for _, project := range strings.Fields(active) {
			if project != m.Project {
				return errors.New("another branch is running")
			}
		}
	}
	if _, err = run(append([]string{"start", "--wait", "--wait-timeout", "60"}, services...)...); err != nil {
		return err
	}
	raw, err = run("ps", "--format", "json")
	if err != nil {
		return err
	}
	up, err := compose.PublicStatus(raw)
	if err != nil || !mapped(up) {
		return errors.New("entry port missing after start")
	}
	// A service without a health check may still be binding its socket.
	for {
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			conn.Close()
			return p.Awake(dir)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// HoldWork protects overlapping CLI commands without serializing them.
// The kernel drops a dead process's lock, so a crash cannot pin a stack.
func HoldWork(dir string) (func(), error) { return holdWork(dir, false) }

// HoldCloneSource also allows a sleeping volume. Block wake while copying it.
func HoldCloneSource(dir string) (func(), error) { return holdWork(dir, true) }

func holdWork(dir string, allowSleeping bool) (func(), error) {
	gate, err := state.AcquireLock(filepath.Join(dir, ".idle.lock"))
	if err != nil {
		return nil, err
	}
	defer gate.Release()
	if p, err := state.ReadIdle(dir); err != nil || (!allowSleeping && p.Sleeping()) {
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

func busyWork(dir string) (bool, error) {
	files, err := filepath.Glob(filepath.Join(dir, ".active-*"))
	for _, f := range files {
		if state.Held(f) {
			return true, nil
		}
	}
	return false, err
}
