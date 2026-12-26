package probe

import "github.com/pedropinheiro75/stackfork/internal/engine/relay"

// OpenStatus uses the disk marker as the project identity. The trial has
// three distinct launches. Only the restored copy gets serial reads.
func OpenStatus(phase string, project [32]byte, wire relay.Wire, role relay.Role, key relay.Key) (*relay.Link, error) {
	route := relay.Route{Project: project, Service: 1}
	open := relay.Open
	switch phase {
	case "status:create":
		route.Generation = 1
	case "status:resume":
		route.Generation = 2
	case "status:restore":
		route.Generation = 3
		open = relay.OpenSeries
	default:
		return nil, errLaunch
	}
	return open(wire, role, route, key)
}
