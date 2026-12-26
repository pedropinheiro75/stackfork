package buildstatus

import (
	"bytes"
	"encoding/json"
	"errors"
)

// ReplySize includes padding and the final newline. A reader can consume
// exactly one response from a stream without waiting for EOF.
const ReplySize = 110

type response struct {
	Request  string `json:"request"`
	Revision string `json:"revision"`
	Build    uint32 `json:"build"`
	Result   string `json:"result"`
}

var errReply = errors.New("invalid build reply")

// Reply binds the recorded result to this request.
func Reply(request string, r Record) ([]byte, error) {
	if !lowerHex(request, 32) {
		return nil, errReply
	}
	if _, err := r.Encode(); err != nil {
		return nil, err
	}
	body, err := json.Marshal(response{request, r.Revision, r.Build, r.Result})
	if err != nil || len(body) >= ReplySize {
		return nil, errReply
	}
	for len(body) < ReplySize-1 {
		body = append(body, ' ')
	}
	return append(body, '\n'), nil
}

// ParseReply checks the exact frame and request. The caller still has to
// compare the record with the expected value or its saved digest.
func ParseReply(body []byte, request string) (Record, error) {
	var v response
	if len(body) != ReplySize || json.Unmarshal(body, &v) != nil {
		return Record{}, errReply
	}
	r := Record{Revision: v.Revision, Build: v.Build, Result: v.Result}
	canonical, err := Reply(request, r)
	if err != nil || !bytes.Equal(body, canonical) {
		return Record{}, errReply
	}
	return r, nil
}
