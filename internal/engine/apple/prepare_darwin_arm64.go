package apple

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/ports"
	"github.com/pedropinheiro75/stackfork/internal/proxy"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// Each sample has a fixed source, rendering and service. None of these
// come from the checkout or the caller of the exported functions.
type sample struct {
	pin, host string
	isolate   func(root, project string) (any, error)
	choose    func(composeplan.Plan) (composeplan.Service, error)
	check     func(root, base string) (int, error)
}

// PrepareSample creates a new private state root for the pinned API.
// It never reads ordinary instance state or reserves a port for later use.
func PrepareSample(root string) (string, error) {
	return prepare(root, sample{
		pin: checkoutPin, host: stableHost, isolate: composeplan.IsolateSample,
		choose: selectAPI, check: CheckPrepared,
	})
}

// PrepareStatusSample does the same for the pinned build status program.
// The API commands refuse its state directory.
func PrepareStatusSample(root string) (string, error) {
	return prepare(root, sample{
		pin: statusCheckoutPin, host: statusHost, isolate: composeplan.IsolateStatusSample,
		choose: selectStatus, check: CheckPreparedStatus,
	})
}

func prepare(root string, want sample) (string, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", composeplan.ErrIdentity
	}
	head, err := trialFile(filepath.Join(root, ".git", "HEAD"), false)
	if err != nil || string(head) != "ref: refs/heads/main\n" {
		return "", composeplan.ErrIdentity
	}
	file := filepath.Join(root, "compose.yaml")
	source, err := trialFile(file, false)
	if err != nil || digest(source) != want.pin {
		return "", composeplan.ErrIdentity
	}
	// Check the checkout files before resolving the directory. On
	// macOS ResolvePath opens the path, which could be a named pipe.
	resolved, err := identity.ResolvePath(root)
	if err != nil || root != resolved || root == "/" || root == "/private" || root == "/private/tmp" {
		return "", composeplan.ErrIdentity
	}
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		return "", err
	}
	model, err := want.isolate(root, project)
	if err != nil {
		return "", err
	}
	plan, err := composeplan.FromIsolated(model, root, "main", fixtureBudget())
	if err != nil {
		return "", err
	}
	service, err := want.choose(plan)
	if err != nil {
		return "", err
	}
	port := state.PortAlloc{Service: service.Name, Target: int(service.Target)}
	window := ports.Range{Start: ports.DefaultStart, End: stablePortEnd}
	// A reusable bind can succeed during TIME_WAIT when the guest's
	// exclusive reservation would fail.
	port.Host, err = ports.Allocate(project, port.Service, port.Target, window, proxy.LoopbackPortBusy)
	if err != nil {
		return "", err
	}
	compose.ApplyPortAllocations(model, map[compose.PortRef]int{{Service: port.Service, Target: port.Target}: port.Host})
	snapshot, err := json.Marshal(model)
	if err != nil {
		return "", err
	}
	manifest := state.Manifest{
		Project: project, Root: root, Branch: "main", Hostname: want.host,
		Files: []string{file}, Inputs: map[string]string{file: want.pin},
		ConfigSHA256: digest(snapshot), Ports: []state.PortAlloc{port},
	}

	base, err := os.MkdirTemp("/private/tmp", "sf-guest-state-")
	if err != nil {
		return "", err
	}
	if err := writeSampleState(base, manifest, snapshot, want.check); err != nil {
		os.RemoveAll(base)
		return "", err
	}
	return base, nil
}

func writeSampleState(base string, manifest state.Manifest, snapshot []byte, check func(root, base string) (int, error)) error {
	dir := filepath.Join(base, manifest.Project)
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), snapshot, 0600); err != nil {
		return err
	}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), manifest); err != nil {
		return err
	}
	// Repeat admission after the port probe, including both checkout files.
	_, err := check(manifest.Root, base)
	return err
}
