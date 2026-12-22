package guest

import "os"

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

// StartPartialProbe leaves the next replacement unfinished on a fresh checkout.
func (s *Supervisor) StartPartialProbe(budget Budget, ready *os.File) (*Child, *[3]*Probe, error) {
	return s.startProbe(budget, ready, "api:partial", VolumeA)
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
		probes[i] = &Probe{request: send, response: receive}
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
