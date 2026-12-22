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
	if len(data) > 1<<20 {
		return Plan{}, ErrUnsupported
	}
	raw, err := compose.DecodeJSON(data)
	if err != nil {
		return Plan{}, ErrUnsupported
	}
	// Compare without indentation so deeply nested invalid input cannot
	// expand during formatting. Reject duplicate keys and trailing data.
	var compact bytes.Buffer
	canonical, err := json.Marshal(raw)
	if err != nil || json.Compact(&compact, data) != nil || !bytes.Equal(canonical, compact.Bytes()) {
		return Plan{}, ErrUnsupported
	}
	model, _ := raw.(object)
	networks, _ := model["networks"].(object)
	network, _ := networks["default"].(object)
	if ipam, ok := network["ipam"].(object); ok && len(ipam) == 0 {
		delete(network, "ipam")
	}

	services, _ := model["services"].(object)
	if port != nil {
		s, _ := services[port.Service].(object)
		ports, _ := s["ports"].([]any)
		if len(services) != 1 || len(ports) != 1 || port.Host < 1 || port.Host > 65535 {
			return Plan{}, ErrUnsupported
		}
		mapping, _ := ports[0].(object)
		if mapping["published"] != strconv.Itoa(port.Host) || int(number(mapping["target"], 16)) != port.Target {
			return Plan{}, ErrUnsupported
		}
		// Only remove the matched publication. FromIsolated still checks
		// the address, protocol, target and all other fields.
		delete(mapping, "published")
	}

	// Compose config can spell omitted commands as null and render memory
	// in bytes. An empty command array is an override and must be refused.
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
	return FromIsolated(model, root, branch, available)
}
