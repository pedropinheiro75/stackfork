package guest

import (
	"os"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
)

// StatusOperation fixes the protocol for one pair of supervisor pipes.
type StatusOperation uint8

const (
	StatusChallenge StatusOperation = iota + 1
	StatusCreate
	StatusRead
	StatusSeries
)

// NewStatusProbe takes ownership of the two pipe ends on success. The
// supervisor supplies the expected record independently of the job's reply.
// Only the readiness challenge ignores the record.
func NewStatusProbe(send, receive *os.File, op StatusOperation, expected buildstatus.Record) (*Probe, error) {
	if send == nil || receive == nil || send == receive {
		return nil, os.ErrInvalid
	}
	p := &Probe{request: send, response: receive}
	switch op {
	case StatusChallenge:
		p.statusReply = func(token string) (string, error) {
			// Exchange has already checked the length and hex digits.
			if strings.ToLower(token) != token {
				return "", os.ErrInvalid
			}
			return "status:" + token, nil
		}
	case StatusCreate, StatusRead, StatusSeries:
		record, err := expected.Encode()
		if err != nil {
			return nil, err
		}
		if op == StatusSeries {
			p.more = RestoredReads - 1
		}
		p.statusReply = func(token string) (string, error) {
			if op == StatusCreate && token != record {
				return "", os.ErrInvalid
			}
			// Compare the entire frame, including its padding and final LF.
			body, err := buildstatus.Reply(token, expected)
			return string(body), err
		}
	default:
		return nil, os.ErrInvalid
	}
	return p, nil
}
