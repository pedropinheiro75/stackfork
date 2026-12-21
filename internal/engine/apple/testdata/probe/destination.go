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

// RetryPhase is the only checkout that starts a second replacement.
const RetryPhase = "checkout-in-place"

// RetryDestination accepts only the fixed generation after the failed wake.
// The normal shared wake profile keeps its one-successor limit.
func (p Launch) RetryDestination(phase string, route relay.Route) (Destination, error) {
	if phase != RetryPhase || !p.valid() || p.Mode != SharedWake || p.Primary.Generation != 3 {
		return Destination{}, errLaunch
	}
	want := p.Primary
	want.Generation += 2
	if route != want {
		return Destination{}, errLaunch
	}
	return Destination{route, netip.MustParseAddrPort("10.2.0.2:18080")}, nil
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
