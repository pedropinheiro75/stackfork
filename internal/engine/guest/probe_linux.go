package guest

import "os"

type probeEnds struct {
	input, output *os.File
}

// StartProbe supplies no volume, secret, socket or caller-selected file
// to the job. The job and the supervisor each close their own ends.
func (s *Supervisor) StartProbe(budget Budget, ready *os.File) (*Child, *Probe, error) {
	input, send, err := os.Pipe()
	if err != nil {
		return nil, nil, err
	}
	defer input.Close()
	receive, output, err := os.Pipe()
	if err != nil {
		send.Close()
		return nil, nil, err
	}
	defer output.Close()
	child, err := s.start("api", budget, ready, NoVolume, nil, &probeEnds{input, output})
	if err != nil {
		send.Close()
		receive.Close()
		return nil, nil, err
	}
	child.probe = &Probe{request: send, response: receive}
	return child, child.probe, nil
}
