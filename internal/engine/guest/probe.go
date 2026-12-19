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

// Probe is a single request to the diskless API fixture. It owns only
// the supervisor ends of two anonymous pipes.
type Probe struct {
	request, response *os.File
	used              atomic.Bool
}

func (p *Probe) close() {
	p.request.Close()
	p.response.Close()
}

// Exchange consumes the pipes on the first attempt, including failure.
// EOF after the fixed frame is part of the protocol in each direction.
func (p *Probe) Exchange(ctx context.Context, token string) ([]byte, error) {
	if p.used.Swap(true) {
		return nil, os.ErrClosed
	}
	defer p.close()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(token) != 32 {
		return nil, os.ErrInvalid
	}
	if _, err := hex.DecodeString(token); err != nil {
		return nil, os.ErrInvalid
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
	if err := p.request.Close(); err != nil {
		return nil, err
	}
	want := "api:" + token
	body, err := io.ReadAll(io.LimitReader(p.response, int64(len(want)+1)))
	if err != nil {
		return nil, err
	}
	if string(body) != want {
		return nil, errors.New("unexpected job response")
	}
	return body, ctx.Err()
}
