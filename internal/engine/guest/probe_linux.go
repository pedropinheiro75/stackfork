package guest

import (
	"os"
	"syscall"
)

type probeEnds [3]struct {
	input, output *os.File
}

// StartProbe reserves two client exchanges and a startup check.
// No volume, secret, socket or caller-selected file is available to the job.
func (s *Supervisor) StartProbe(budget Budget, ready *os.File) (*Child, *[3]*Probe, error) {
	return s.startProbe(budget, ready, "api", NoVolume)
}

// StartPeerProbe gives the diskless peer a fixed number of read-only requests.
func (s *Supervisor) StartPeerProbe(budget Budget, ready *os.File) (*Child, *[3]*Probe, error) {
	return s.startProbe(budget, ready, "api:peer", NoVolume)
}

// StartCheckoutProbe grants only volume A on the prepared branch's private disk.
func (s *Supervisor) StartCheckoutProbe(budget Budget, ready *os.File, fresh bool) (*Child, *[3]*Probe, error) {
	mode := "api:resume"
	if fresh {
		mode = "api:create"
	}
	return s.startProbe(budget, ready, mode, VolumeA)
}

// StartSecondCheckoutProbe gives only the paired checkout its own fixed
// lease on volume B. The job uses the same pinned binary and two pipes.
func (s *Supervisor) StartSecondCheckoutProbe(budget Budget, ready *os.File, fresh bool) (*Child, *[3]*Probe, error) {
	mode := "api:resume"
	if fresh {
		mode = "api:create"
	}
	return s.startProbe(budget, ready, mode, VolumeB)
}

// StartRestoredProbe allows repeated reads only on the restored checkout.
func (s *Supervisor) StartRestoredProbe(budget Budget, ready *os.File) (*Child, *[3]*Probe, error) {
	return s.startProbe(budget, ready, "api:restore", VolumeA)
}

// StartSecondRestoredProbe allows the same repeated reads only on the lease of
// the second paired checkout.
func (s *Supervisor) StartSecondRestoredProbe(budget Budget, ready *os.File) (*Child, *[3]*Probe, error) {
	return s.startProbe(budget, ready, "api:restore", VolumeB)
}

// StartPartialProbe leaves the next replacement unfinished on a fresh checkout.
func (s *Supervisor) StartPartialProbe(budget Budget, ready *os.File) (*Child, *[3]*Probe, error) {
	return s.startProbe(budget, ready, "api:partial", VolumeA)
}

// StartStatusProbe uses the operation and build selected at admission.
// On a read boot the first pair is closed before the job starts.
func (s *Supervisor) StartStatusProbe(budget Budget, ready *os.File) (*Child, *[3]*Probe, error) {
	if s.statusMode == "" || s.sequence != 0 {
		return nil, nil, syscall.EINVAL
	}
	return s.startProbe(budget, ready, s.statusMode, VolumeA)
}

func (s *Supervisor) startProbe(budget Budget, ready *os.File, mode string, volume Volume) (*Child, *[3]*Probe, error) {
	var ends probeEnds
	var probes [3]*Probe
	var child *Child
	defer func() {
		for i, pair := range ends {
			if pair.input != nil {
				pair.input.Close()
			}
			if pair.output != nil {
				pair.output.Close()
			}
			if child == nil && probes[i] != nil {
				probes[i].close()
			}
		}
	}()
	for i := range ends {
		input, send, err := os.Pipe()
		if err != nil {
			return nil, nil, err
		}
		ends[i].input = input
		receive, output, err := os.Pipe()
		if err != nil {
			send.Close()
			return nil, nil, err
		}
		ends[i].output = output
		if s.statusMode == "" {
			probes[i] = &Probe{request: send, response: receive}
			continue
		}
		op := [...]StatusOperation{StatusCreate, StatusRead, StatusChallenge}[i]
		if i == 1 && mode == "status:restore" {
			op = StatusSeries
		}
		probes[i], err = NewStatusProbe(send, receive, op, s.expected)
		if err != nil {
			send.Close()
			receive.Close()
			return nil, nil, err
		}
		if i == 0 && mode != "status:create" {
			probes[i].used.Store(true)
			probes[i].close()
		}
	}
	probes[1].previous = mode == "api:resume" || mode == "api:restore"
	if mode == "api:peer" {
		probes[1].peer = true
		probes[1].more = PeerReads - 1
	} else if mode == "api:restore" {
		probes[1].more = RestoredReads - 1
	}
	child, err := s.start(mode, budget, ready, volume, nil, &ends)
	if err != nil {
		return nil, nil, err
	}
	child.probes = &probes
	return child, &probes, nil
}
