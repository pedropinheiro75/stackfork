package probe

import (
	"encoding/binary"
	"errors"
	"math"

	"github.com/pedropinheiro75/stackfork/internal/engine/grant"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// The standalone owner starts directly from Stopped at generation 1.
const (
	CycleCreate   = "cycle-create"
	CycleRead     = "cycle-read"
	CycleWarm     = "cycle-warm"
	CycleSession  = "cycle-session"
	CycleContinue = "cycle-continue"
	CycleAgain    = "cycle-again"
)

// ReadWake closes the write pipe before publishing any application slot.
func ReadWake(phase string) bool {
	switch phase {
	case CycleRead, CycleWarm, CycleContinue, CycleAgain, "checkout-wake", "checkout-retry":
		return true
	}
	return false
}

// SerialReads selects the same API and relay profile on both sides of init.
func SerialReads(phase string) bool {
	return phase == CycleWarm || phase == CycleContinue || phase == "checkout-restore" || phase == "checkout-wake" || phase == "checkout-retry"
}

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
	if err != nil || n != len(raw) || !p.valid() {
		return Launch{}, errLaunch
	}
	return p, nil
}

func (p Launch) valid() bool {
	if p.Version != 1 || p.Mode > SharedWake {
		return false
	}
	generation := p.Primary.Generation
	if (p.Mode == SharedWake && generation == math.MaxUint64) || generation == 0 || p.Primary.Project != ([32]byte{1}) || p.Primary.Service != 1 {
		return false
	}
	var peer relay.Route
	if Shared(p.Mode) {
		if (Retires(p.Mode) && generation < 2) || (p.Mode == TwoProjects && generation > math.MaxUint64-7) {
			return false
		}
		peer = relay.Route{Project: [32]byte{2}, Generation: PeerGeneration(p.Mode, generation), Service: 1}
	}
	scope := grant.Scope{Project: p.Primary.Project, Generation: generation, Job: 1}
	budget := guest.Budget{CPU: 500, Memory: 64 << 20, Tasks: 32}
	return p.Peer == peer && p.File == scope && p.Budget == budget
}
