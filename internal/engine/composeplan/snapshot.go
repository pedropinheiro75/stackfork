package composeplan

import (
	"bytes"
	"encoding/json"
	"strconv"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// FromSnapshot accepts the isolated compose.json written by prepare with
// random ports. The caller must verify the source, manifest and snapshot
// digest first. The saved model cannot describe fields removed by isolation.
func FromSnapshot(data []byte, root, branch string, available guest.Budget) (Plan, error) {
	return fromSnapshot(data, root, branch, available, nil)
}

// FromStableSnapshot checks one service against a trusted allocation from
// prepare. Verify the same inputs as FromSnapshot first. The caller must
// reserve that exact host port separately and refuse a conflict.
func FromStableSnapshot(data []byte, root, branch string, available guest.Budget, port state.PortAlloc) (Plan, error) {
	return fromSnapshot(data, root, branch, available, &port)
}

func fromSnapshot(data []byte, root, branch string, available guest.Budget, port *state.PortAlloc) (Plan, error) {
	model, err := decodeSnapshot(data)
	if err != nil {
		return Plan{}, err
	}
	if port != nil {
		services, _ := model["services"].(object)
		if len(services) != 1 || !unpublish(services, *port) {
			return Plan{}, ErrUnsupported
		}
	}
	return FromIsolated(model, root, branch, available)
}

// decodeSnapshot reads canonical JSON and removes only the defaults that
// Compose adds when it renders a project. It does not validate the model.
// A document that is not an object returns nil, which planners refuse.
func decodeSnapshot(data []byte) (object, error) {
	if len(data) > 1<<20 {
		return nil, ErrUnsupported
	}
	raw, err := compose.DecodeJSON(data)
	if err != nil {
		return nil, ErrUnsupported
	}
	// Compare without indentation so deeply nested invalid input cannot
	// expand during formatting. Reject duplicate keys and trailing data.
	var compact bytes.Buffer
	canonical, err := json.Marshal(raw)
	if err != nil || json.Compact(&compact, data) != nil || !bytes.Equal(canonical, compact.Bytes()) {
		return nil, ErrUnsupported
	}
	model, _ := raw.(object)
	networks, _ := model["networks"].(object)
	network, _ := networks["default"].(object)
	if ipam, ok := network["ipam"].(object); ok && len(ipam) == 0 {
		delete(network, "ipam")
	}

	// Compose config can spell omitted commands as null and render memory
	// in bytes. An empty command array is an override and must be refused.
	services, _ := model["services"].(object)
	for _, value := range services {
		s, _ := value.(object)
		for _, key := range []string{"command", "entrypoint"} {
			if s[key] == nil {
				delete(s, key)
			}
		}
		if memory, ok := s["mem_limit"].(string); ok {
			n := positive(memory, 52)
			if n > 0 && n%(1<<20) == 0 {
				s["mem_limit"] = strconv.FormatUint(n>>20, 10) + "m"
			}
		}
	}
	return model, nil
}

// unpublish removes the host port of a service's only mapping when it
// matches the trusted allocation exactly. FromIsolated still checks the
// address, protocol, target and all other fields.
func unpublish(services object, port state.PortAlloc) bool {
	s, _ := services[port.Service].(object)
	ports, _ := s["ports"].([]any)
	if len(ports) != 1 || port.Host < 1 || port.Host > 65535 {
		return false
	}
	mapping, _ := ports[0].(object)
	if mapping["published"] != strconv.Itoa(port.Host) || int(number(mapping["target"], 16)) != port.Target {
		return false
	}
	delete(mapping, "published")
	return true
}
