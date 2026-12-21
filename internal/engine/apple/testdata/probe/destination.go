package probe

import (
	"net/netip"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// Destination ties one service in the trusted guest to one admitted route.
// The host cannot provide an address, name, port or transport.
type Destination struct {
	route  relay.Route
	target netip.AddrPort
}

func (p Launch) Destination(route relay.Route) (Destination, error) {
	if !p.valid() {
		return Destination{}, errLaunch
	}
	next := p.Primary
	next.Generation++
	switch {
	case route == p.Primary, p.Mode == SharedWake && route == next:
		return Destination{route, netip.MustParseAddrPort("10.2.0.2:18080")}, nil
	case Shared(p.Mode) && route == p.Peer:
		return Destination{route, netip.MustParseAddrPort("10.1.0.2:18080")}, nil
	default:
		return Destination{}, errLaunch
	}
}

func (d Destination) Allows(route relay.Route, name, network string, target netip.AddrPort) bool {
	return d.target.IsValid() && route == d.route && name == "api" && network == "tcp4" && target == d.target
}
