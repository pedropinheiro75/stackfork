package probe

import (
	"encoding/binary"
	"errors"
	"math"

	"github.com/pedropinheiro75/stackfork/internal/engine/grant"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// Launch describes the diskless relay fixture in the trusted boot image.
// Budget applies to each job. Only the primary job may receive a file.
type Launch struct {
	Version       byte
	Mode          byte
	Primary, Peer relay.Route
	File          grant.Scope
	Budget        guest.Budget
}

var errLaunch = errors.New("invalid guest launch policy")

// Admit checks the entire profile before guest init creates any service.
func Admit(raw []byte) (Launch, error) {
	var p Launch
	n, err := binary.Decode(raw, binary.BigEndian, &p)
	if err != nil || n != len(raw) || p.Version != 1 || p.Mode > StopProject {
		return Launch{}, errLaunch
	}
	generation := p.Primary.Generation
	if generation == 0 || p.Primary.Project != ([32]byte{1}) || p.Primary.Service != 1 {
		return Launch{}, errLaunch
	}
	var peer relay.Route
	if Shared(p.Mode) {
		if (p.Mode == StopProject && generation < 2) || (p.Mode == TwoProjects && generation > math.MaxUint64-7) {
			return Launch{}, errLaunch
		}
		peer = relay.Route{Project: [32]byte{2}, Generation: PeerGeneration(p.Mode, generation), Service: 1}
	}
	scope := grant.Scope{Project: p.Primary.Project, Generation: generation, Job: 1}
	budget := guest.Budget{CPU: 500, Memory: 64 << 20, Tasks: 32}
	if p.Peer != peer || p.File != scope || p.Budget != budget {
		return Launch{}, errLaunch
	}
	return p, nil
}
