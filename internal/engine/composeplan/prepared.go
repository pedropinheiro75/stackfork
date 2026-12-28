package composeplan

import (
	"slices"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// Binding pairs an approved service with its stable loopback host port.
type Binding struct {
	Service Service
	Host    uint16
}

// Prepared is a validated plan for one launch of a prepared project. It
// neither reserves host ports nor grants permission to start a service.
type Prepared struct {
	launch   *Launch
	bindings []Binding
}

// PlanPrepared checks the isolated compose.json written by prepare against
// the stable allocations in its manifest. Every service needs exactly one
// allocation and one mapping, with a host port that no other service uses.
// The caller must first verify the source, manifest identity and snapshot
// digest. Before a launch it must also reserve each host port, check the
// image policy and reserve the budget.
func PlanPrepared(data []byte, root, branch string, available guest.Budget, generation uint64, ports []state.PortAlloc) (*Prepared, error) {
	model, err := decodeSnapshot(data)
	if err != nil {
		return nil, err
	}
	services, _ := model["services"].(object)
	if len(ports) != len(services) {
		return nil, ErrUnsupported
	}
	// Equal counts and unique names give every service one allocation.
	hosts := make(map[string]uint16, len(ports))
	used := make(map[int]bool, len(ports))
	for _, port := range ports {
		if _, bound := hosts[port.Service]; bound || used[port.Host] || !unpublish(services, port) {
			return nil, ErrUnsupported
		}
		hosts[port.Service] = uint16(port.Host) // unpublish checked the range
		used[port.Host] = true
	}
	launch, err := PlanLaunch(model, root, branch, available, generation)
	if err != nil {
		return nil, err
	}
	p := &Prepared{launch: launch}
	for _, service := range launch.plan.Services {
		p.bindings = append(p.bindings, Binding{Service: service, Host: hosts[service.Name]})
	}
	return p, nil
}

// Launch returns the dependency graph for this generation. Use its Check
// method before each start.
func (p *Prepared) Launch() *Launch { return p.launch }

// Bindings returns a copy of the approved bindings in service name order.
func (p *Prepared) Bindings() []Binding { return slices.Clone(p.bindings) }
