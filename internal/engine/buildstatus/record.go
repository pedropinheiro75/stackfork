// Package buildstatus describes one recorded build in a trusted guest trial.
// The revision and result are claims from the caller.
package buildstatus

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
)

const RecordSize = 32

type Record struct {
	Revision string
	Build    uint32
	Result   string
}

var errRecord = errors.New("invalid build record")

func lowerHex(s string, size int) bool {
	if len(s) != size {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// Encode returns the canonical handoff value with no trailing newline.
func (r Record) Encode() (string, error) {
	if !lowerHex(r.Revision, 12) || r.Revision == "000000000000" || r.Build == 0 {
		return "", errRecord
	}
	var b [RecordSize / 2]byte
	b[0] = 1
	switch r.Result {
	case "passed":
		b[1] = 1
	case "failed":
		b[1] = 2
	default:
		return "", errRecord
	}
	hex.Decode(b[2:8], []byte(r.Revision))
	binary.BigEndian.PutUint32(b[8:12], r.Build)
	return hex.EncodeToString(b[:]), nil
}

// ParseRecord rejects alternate encodings and nonzero reserved bytes.
func ParseRecord(s string) (Record, error) {
	if len(s) != RecordSize {
		return Record{}, errRecord
	}
	b, err := hex.DecodeString(s)
	if err != nil {
		return Record{}, errRecord
	}
	r := Record{Revision: s[4:16], Build: binary.BigEndian.Uint32(b[8:12])}
	switch b[1] {
	case 1:
		r.Result = "passed"
	case 2:
		r.Result = "failed"
	}
	if canonical, err := r.Encode(); err != nil || canonical != s {
		return Record{}, errRecord
	}
	return r, nil
}
