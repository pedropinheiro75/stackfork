package probe

import "encoding/binary"

const (
	PairCreate = "pair-create"
	PairResume = "pair-resume"
)

// PairDisk binds the two fixed slots to the prepared project digests.
// Proof holds a random hex value on creation and only its digest on resume.
type PairDisk [2]struct {
	Project    [32]byte
	Volume     uint32
	Generation uint64
	Proof      [32]byte
}

func DecodePair(phase string, data []byte) (PairDisk, error) {
	var p PairDisk
	n, err := binary.Decode(data, binary.BigEndian, &p)
	if err != nil || n != len(data) || p[0].Project == p[1].Project || p[0].Proof == p[1].Proof {
		return PairDisk{}, errLaunch
	}
	gen := uint64(2)
	if phase == PairResume {
		gen++
	} else if phase != PairCreate {
		return PairDisk{}, errLaunch
	}
	for i, item := range p {
		if item.Project == ([32]byte{}) || item.Volume != uint32(i+1) || item.Generation != gen || item.Proof == ([32]byte{}) {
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
