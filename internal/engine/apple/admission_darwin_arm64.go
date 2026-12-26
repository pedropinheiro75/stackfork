// Package apple checks the pinned samples used in the Apple silicon VM trials.
package apple

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/ports"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// Pin the source before passing it to Compose, which can read other files.
const checkoutPin = "770e4d55c7685105236f61e7ea5f81bd8bfe323ee1db0a52b17c50e0a9f030e6"
const statusCheckoutPin = "12e8fd1bbe3e50be641411ec7f838021e6365f3fd0dd4c37d7a1c6e324d5ee94"

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// Launching commands accept only the API source.
func checkoutIdentity(root, branch, host string, source, snapshot []byte, m *state.Manifest) error {
	return sourceIdentity(root, branch, host, checkoutPin, source, snapshot, m)
}

// Accept only prepare's own private output for the fixed test source.
// Check the original file too. Isolation can remove unsupported options.
func sourceIdentity(root, branch, host, pin string, source, snapshot []byte, m *state.Manifest) error {
	project, err := identity.ProjectName(root, branch)
	path := filepath.Join(root, "compose.yaml")
	if err != nil || m == nil || m.Root != root || m.Branch != branch || m.Project != project || m.Hostname != host ||
		len(m.Files) != 1 || m.Files[0] != path || len(m.Inputs) != 1 || m.Inputs[path] != pin || digest(source) != pin || m.ConfigSHA256 != digest(snapshot) ||
		m.EnvFile != nil || len(m.ResolvedSecrets()) != 0 {
		return composeplan.ErrIdentity
	}
	return nil
}

const stableHost = "stable.localhost"
const statusHost = "status.localhost"

// Keep the test allocation below the desktop app's reserved port.
const stablePortEnd = 25999

func stablePlan(root string, source, snapshot []byte, m *state.Manifest) (composeplan.Plan, error) {
	if err := checkoutIdentity(root, "main", stableHost, source, snapshot, m); err != nil {
		return composeplan.Plan{}, err
	}
	plan, err := allocatedPlan(root, snapshot, m)
	if err != nil {
		return composeplan.Plan{}, err
	}
	if _, err := selectAPI(plan); err != nil {
		return composeplan.Plan{}, err
	}
	return plan, nil
}

// This plan is for checks only. Never pass it to an API launcher.
func statusPlan(root string, source, snapshot []byte, m *state.Manifest) (composeplan.Plan, error) {
	// Refuse the same roots as prepare. On a case-insensitive volume another
	// spelling opens the same files and resolves to the same project, so an
	// edited manifest could otherwise match it. readSample has already read
	// the checkout files, so this never opens a named pipe.
	resolved, err := identity.ResolvePath(root)
	if err != nil || root != resolved || root == "/" || root == "/private" || root == "/private/tmp" {
		return composeplan.Plan{}, composeplan.ErrIdentity
	}
	if err := sourceIdentity(root, "main", statusHost, statusCheckoutPin, source, snapshot, m); err != nil {
		return composeplan.Plan{}, err
	}
	plan, err := allocatedPlan(root, snapshot, m)
	if err != nil {
		return composeplan.Plan{}, err
	}
	if _, err := selectStatus(plan); err != nil {
		return composeplan.Plan{}, err
	}
	return plan, nil
}

// Check the source identity before using the manifest's allocation.
func allocatedPlan(root string, snapshot []byte, m *state.Manifest) (composeplan.Plan, error) {
	if len(m.Ports) != 1 || len(m.Routes)+len(m.HostProcs)+len(m.HostPorts) != 0 {
		return composeplan.Plan{}, composeplan.ErrIdentity
	}
	port := m.Ports[0]
	if port.Host < ports.DefaultStart || port.Host > stablePortEnd {
		return composeplan.Plan{}, composeplan.ErrIdentity
	}
	return composeplan.FromStableSnapshot(snapshot, root, "main", fixtureBudget(), port)
}

func fixtureBudget() guest.Budget {
	return guest.Budget{CPU: 500, Memory: 64 << 20, Tasks: 32}
}

// A valid offline plan can describe workloads this fixture must never run.
func selectAPI(plan composeplan.Plan) (composeplan.Service, error) {
	want := composeplan.Service{Name: "api", Image: "local.invalid/api@" + guest.ApplicationPin, Target: 18080, Budget: fixtureBudget()}
	if len(plan.Services) != 1 || plan.Services[0] != want {
		return composeplan.Service{}, errors.New("Compose plan does not match the guest API fixture")
	}
	return plan.Services[0], nil
}

func selectStatus(plan composeplan.Plan) (composeplan.Service, error) {
	want := composeplan.Service{Name: "status", Image: "local.invalid/status@" + guest.StatusPin, Target: 18081, Budget: fixtureBudget()}
	if len(plan.Services) != 1 || plan.Services[0] != want {
		return composeplan.Service{}, errors.New("Compose plan does not match the guest status fixture")
	}
	return plan.Services[0], nil
}

// CheckPrepared reports the recorded port of the pinned main checkout.
// It neither probes the port nor reserves it for a later launch.
func CheckPrepared(root, base string) (int, error) {
	p, err := readPrepared(root, base)
	if err != nil {
		return 0, composeplan.ErrIdentity
	}
	return p.manifest.Ports[0].Host, nil
}

// CheckPreparedStatus makes the same checks for the build status sample.
// It returns only the port, so no launcher can take the result as an API.
func CheckPreparedStatus(root, base string) (int, error) {
	p, err := readSample(root, base, statusPlan)
	if err != nil {
		return 0, composeplan.ErrIdentity
	}
	return p.manifest.Ports[0].Host, nil
}

// Launching commands require this type, which only readPrepared returns.
type preparedAPI preparedSample

type preparedSample struct {
	manifest         state.Manifest
	plan             composeplan.Plan
	source, snapshot []byte
	manifestHash     string
}

// The manifest binds both file digests and the allocation. A different
// valid prepare must not silently replace the one we checked before a wait.
func (p preparedAPI) current(root, base string) error {
	got, err := readPrepared(root, base)
	if err != nil || got.manifestHash != p.manifestHash {
		return composeplan.ErrIdentity
	}
	return nil
}

func readPrepared(root, base string) (preparedAPI, error) {
	p, err := readSample(root, base, stablePlan)
	return preparedAPI(p), err
}

// The plan function must pin the source and service for one workload.
func readSample(root, base string, admit func(string, []byte, []byte, *state.Manifest) (composeplan.Plan, error)) (preparedSample, error) {
	for _, path := range []string{root, base} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path {
			return preparedSample{}, composeplan.ErrIdentity
		}
	}
	head, err := trialFile(filepath.Join(root, ".git", "HEAD"), false)
	if err != nil || string(head) != "ref: refs/heads/main\n" {
		return preparedSample{}, composeplan.ErrIdentity
	}
	project, err := identity.ProjectName(root, "main")
	if err != nil || root == base {
		return preparedSample{}, composeplan.ErrIdentity
	}
	dir := filepath.Join(base, project)
	data, err := trialFile(filepath.Join(dir, "manifest.json"), true)
	var m state.Manifest
	if err != nil || json.Unmarshal(data, &m) != nil {
		return preparedSample{}, composeplan.ErrIdentity
	}
	// Only the fields written by a fresh prepare of this fixture are
	// allowed. Require WritePrivate's encoding, including its final newline.
	allowed := state.Manifest{
		Project: m.Project, Root: m.Root, Branch: m.Branch, Hostname: m.Hostname,
		Files: m.Files, Inputs: m.Inputs, ConfigSHA256: m.ConfigSHA256, Ports: m.Ports,
	}
	canonical, err := json.MarshalIndent(allowed, "", "  ")
	if err != nil || !bytes.Equal(data, append(canonical, '\n')) {
		return preparedSample{}, composeplan.ErrIdentity
	}
	source, err := trialFile(filepath.Join(root, "compose.yaml"), false)
	if err != nil {
		return preparedSample{}, composeplan.ErrIdentity
	}
	snapshot, err := trialFile(filepath.Join(dir, "compose.json"), true)
	if err != nil {
		return preparedSample{}, composeplan.ErrIdentity
	}
	plan, err := admit(root, source, snapshot, &m)
	if err != nil {
		return preparedSample{}, composeplan.ErrIdentity
	}
	return preparedSample{manifest: m, plan: plan, source: source, snapshot: snapshot, manifestHash: digest(data)}, nil
}

func trialFile(path string, private bool) ([]byte, error) {
	return boundedFile(path, private, 1<<20)
}

func boundedFile(path string, private bool, limit int64) ([]byte, error) {
	file, err := openBounded(path, private, limit)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, composeplan.ErrIdentity
	}
	return data, nil
}

func openBounded(path string, private bool, limit int64) (*os.File, error) {
	// Darwin's O_NOFOLLOW_ANY rejects links in parent directories too.
	const noFollowAny = 0x20000000
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, composeplan.ErrIdentity
	}
	file, err := os.OpenFile(path, os.O_RDONLY|noFollowAny|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, composeplan.ErrIdentity
	}
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) || !actual.Mode().IsRegular() || actual.Size() > limit || private && actual.Mode().Perm() != 0600 {
		file.Close()
		return nil, composeplan.ErrIdentity
	}
	return file, nil
}
