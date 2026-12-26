package apple

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/ports"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// PrepareSample creates a new private state root for the pinned API.
// It never reads ordinary instance state or reserves a port for later use.
func PrepareSample(root string) (string, error) {
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return "", composeplan.ErrIdentity
	}
	head, err := trialFile(filepath.Join(root, ".git", "HEAD"), false)
	if err != nil || string(head) != "ref: refs/heads/main\n" {
		return "", composeplan.ErrIdentity
	}
	file := filepath.Join(root, "compose.yaml")
	source, err := trialFile(file, false)
	if err != nil || digest(source) != checkoutPin {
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
	model, err := composeplan.IsolateSample(root, project)
	if err != nil {
		return "", err
	}
	plan, err := composeplan.FromIsolated(model, root, "main", fixtureBudget())
	if err != nil {
		return "", err
	}
	api, err := selectAPI(plan)
	if err != nil {
		return "", err
	}
	port := state.PortAlloc{Service: api.Name, Target: int(api.Target)}
	window := ports.Range{Start: ports.DefaultStart, End: stablePortEnd}
	port.Host, err = ports.Allocate(project, port.Service, port.Target, window, ports.Bound)
	if err != nil {
		return "", err
	}
	compose.ApplyPortAllocations(model, map[compose.PortRef]int{{Service: port.Service, Target: port.Target}: port.Host})
	snapshot, err := json.Marshal(model)
	if err != nil {
		return "", err
	}
	manifest := state.Manifest{
		Project: project, Root: root, Branch: "main", Hostname: stableHost,
		Files: []string{file}, Inputs: map[string]string{file: checkoutPin},
		ConfigSHA256: digest(snapshot), Ports: []state.PortAlloc{port},
	}

	base, err := os.MkdirTemp("/private/tmp", "sf-guest-state-")
	if err != nil {
		return "", err
	}
	if err := writeSampleState(base, manifest, snapshot); err != nil {
		os.RemoveAll(base)
		return "", err
	}
	return base, nil
}

func writeSampleState(base string, manifest state.Manifest, snapshot []byte) error {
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
	_, err := CheckPrepared(manifest.Root, base)
	return err
}
