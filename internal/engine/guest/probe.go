package guest

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"sync/atomic"
	"time"
)

// RestoredReads is the fixed read budget in the standalone API.
const RestoredReads = 32

// PeerReads covers both sides of the primary sleep, wake and stop.
const PeerReads = 5

// Probe owns the supervisor ends of two anonymous pipes.
type Probe struct {
	request, response *os.File
	used              atomic.Bool
	more              int // Non-final frames remaining, protected by used.
	peer              bool
	previous          bool                         // Only the second pipe after a checkout restart.
	statusReply       func(string) (string, error) // Bound before the first status request.
}

func (p *Probe) close() {
	p.request.Close()
	p.response.Close()
}

// Exchange closes the pipes on failure and after the final frame.
// Only peer and restored reads can keep the same pipes across successful exchanges.
// A failed create exchange does not establish whether the write took effect.
func (p *Probe) Exchange(ctx context.Context, token string) ([]byte, error) {
	if p.used.Swap(true) {
		return nil, os.ErrClosed
	}
	keep := false
	defer func() {
		if keep {
			p.more--
			p.used.Store(false)
		} else {
			p.close()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(token) != 32 {
		return nil, os.ErrInvalid
	}
	if _, err := hex.DecodeString(token); err != nil {
		return nil, os.ErrInvalid
	}
	want := "api:" + token
	if p.statusReply != nil {
		reply, err := p.statusReply(token)
		if err != nil {
			return nil, err
		}
		want = reply
	} else if p.peer {
		want = "peer:" + token
	}
	deadline := time.Now().Add(time.Second)
	if err := p.request.SetWriteDeadline(deadline); err != nil {
		return nil, err
	}
	if err := p.response.SetReadDeadline(deadline); err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, p.close)
	defer stop()
	if _, err := io.WriteString(p.request, token); err != nil {
		return nil, err
	}
	if p.more == 0 {
		if err := p.request.Close(); err != nil {
			return nil, err
		}
	}
	size := len(want)
	if p.previous {
		size += 1 + 32
	}
	var body []byte
	var err error
	if p.more > 0 {
		body = make([]byte, size)
		_, err = io.ReadFull(p.response, body)
	} else {
		body, err = io.ReadAll(io.LimitReader(p.response, int64(size+1)))
	}
	if err != nil {
		return nil, err
	}
	if len(body) != size || string(body[:len(want)]) != want {
		return nil, errors.New("unexpected job response")
	}
	if p.previous {
		// The host checks the saved value against its previous request.
		if _, err := hex.DecodeString(string(body[len(want)+1:])); err != nil || body[len(want)] != ':' {
			return nil, errors.New("invalid previous API value")
		}
	}
	if !stop() || ctx.Err() != nil {
		return nil, ctx.Err()
	}
	keep = p.more > 0
	return body, nil
}
