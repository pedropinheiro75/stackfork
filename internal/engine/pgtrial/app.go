//go:build linux || darwin

package pgtrial

import (
	"context"
	"errors"
	"fmt"
	"os"
)

// RunVisitApp owns four distinct pipe ends. The supervisor sends counted
// requests and receives JSON. Only the application talks to the database job.
func RunVisitApp(ctx context.Context, prior int64, requests, replies, dbRequests, dbReplies *os.File) error {
	// The outer pair can fail validation before DriveVisits takes ownership.
	defer dbRequests.Close()
	defer dbReplies.Close()
	return withVisitPipes(ctx, requests, replies, func(p *visitPipes) error {
		if requests == dbRequests || requests == dbReplies || replies == dbRequests || replies == dbReplies {
			return errors.New("aliased application pipes")
		}
		if err := DriveVisits(ctx, prior, &visitApp{visitPipes: p}, dbRequests, dbReplies); err != nil {
			return err
		}
		return p.send('D')
	})
}

type visitApp struct {
	*visitPipes
	visits int
}

func (a *visitApp) Next(context.Context) (bool, error) {
	tag, err := a.receive()
	if err != nil {
		return false, err
	}
	switch tag {
	case 'J':
		if a.visits < VisitLimit {
			return true, nil
		}
	case 'S':
		if a.end() {
			return false, nil
		}
	}
	return false, errors.New("unexpected application request")
}

func (a *visitApp) Reply(_ context.Context, total int64) error {
	a.total = total
	a.visits++
	_, err := a.out.Write(visitJSON(total))
	return err
}

func visitJSON(total int64) []byte {
	return fmt.Appendf(nil, `{"visits":%d}`, total)
}
