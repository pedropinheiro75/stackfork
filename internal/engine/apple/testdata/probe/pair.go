package probe

import (
	"encoding/binary"

	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

const (
	PairCreate     = "pair-create"
	PairResume     = "pair-resume"
	PairHTTP       = "pair-http"
	PairIdle       = "pair-idle"
	PairConcurrent = "pair-concurrent"
	PairStopMain   = "pair-stop-main"
	PairStopTopic  = "pair-stop-topic"
	PairWakeMain   = "pair-wake-main"
	PairWakeTopic  = "pair-wake-topic"
	PairVerify     = "pair-verify"

	// The launcher looks for the name in the output of the guest, so neither
	// of these contains the name of another phase.
	PairReopen     = "pair-reopen-plain"
	PairReopenIdle = "pair-reopen-idle"

	// The same boots with repeated reads. The rule above applies here too.
	PairWarm     = "pair-warm-plain"
	PairWarmIdle = "pair-warm-idle"
)

// Reopens reports a boot on a private copy of the disk of a finished trial.
// PairReopen and PairWarm follow PairHTTP. PairReopenIdle and PairWarmIdle
// follow PairIdle.
func Reopens(phase string) bool {
	return phase == PairReopen || phase == PairReopenIdle || Warms(phase)
}

// Warms reports a boot on such a copy with relay.ProjectReads reads of each
// project. Neither project sleeps or advances in it.
func Warms(phase string) bool { return phase == PairWarm || phase == PairWarmIdle }

func PairRoutes(phase string) bool {
	return WakeTarget(phase) >= 0 || Reopens(phase) || phase == PairVerify || phase == PairHTTP || phase == PairConcurrent || phase == PairStopMain || phase == PairStopTopic
}

// WakeTarget returns the index of the only project that may advance.
func WakeTarget(phase string) int {
	switch phase {
	case PairWakeMain, PairIdle:
		return 0
	case PairWakeTopic:
		return 1
	}
	return -1
}

// Open binds the sleeping project to the relay slot that permits a successor.
// Repeated reads have a profile without any successor.
func (p PairDisk) Open(phase string, wire relay.Wire, role relay.Role, key relay.Key) (*relay.Projects, error) {
	if i := WakeTarget(phase); i >= 0 {
		return relay.OpenProjectCycle(wire, role, p.Route(1-i), p.Route(i), key)
	}
	if Warms(phase) {
		return relay.OpenProjectReads(wire, role, p.Route(0), p.Route(1), key)
	}
	return relay.OpenProjects(wire, role, p.Route(0), p.Route(1), key)
}

// Withdrawn selects the one host route to retire while both reads are live.
func Withdrawn(phase string) int {
	switch phase {
	case PairStopMain:
		return 0
	case PairStopTopic:
		return 1
	}
	return -1
}

// PairDisk binds the two fixed slots to the prepared project digests.
// Proof holds a random hex value on creation and only its digest on resume.
type PairDisk [2]struct {
	Project    [32]byte
	Volume     uint32
	Generation uint64
	Proof      [32]byte
}

func (p PairDisk) Route(i int) relay.Route {
	return relay.Route{Project: p[i].Project, Generation: p[i].Generation, Service: 1}
}

func DecodePair(phase string, data []byte) (PairDisk, error) {
	var p PairDisk
	n, err := binary.Decode(data, binary.BigEndian, &p)
	if err != nil || n != len(data) || p[0].Project == p[1].Project || p[0].Proof == p[1].Proof {
		return PairDisk{}, errLaunch
	}
	var gen uint64
	switch phase {
	case PairCreate:
		gen = 2
	case PairResume:
		gen = 3
	case PairHTTP, PairIdle:
		gen = 4
	case PairConcurrent:
		gen = 5
	case PairStopMain:
		gen = 6
	case PairStopTopic:
		gen = 7
	case PairWakeMain:
		gen = 8
	case PairWakeTopic:
		gen = 9
	case PairVerify:
		gen = 11
	case PairReopen, PairReopenIdle, PairWarm, PairWarmIdle:
		gen = 5
	default:
		return PairDisk{}, errLaunch
	}
	for i, item := range p {
		want := gen
		if (phase == PairWakeTopic || phase == PairReopenIdle || phase == PairWarmIdle) && i == 0 {
			// The first project already advanced once during the preceding boot.
			want++
		}
		if item.Project == ([32]byte{}) || item.Volume != uint32(i+1) || item.Generation != want || item.Proof == ([32]byte{}) {
			return PairDisk{}, errLaunch
		}
		if phase == PairCreate {
			for _, c := range item.Proof {
				if !(c >= 'a' && c <= 'f' || c >= '0' && c <= '9') {
					return PairDisk{}, errLaunch
				}
			}
		}
	}
	return p, nil
}
