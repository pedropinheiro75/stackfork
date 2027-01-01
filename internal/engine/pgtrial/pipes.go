//go:build linux || darwin

package pgtrial

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
)

// ServeVisitPipes runs one database session. It owns the request reader
// and reply writer. Only a clean server shutdown confirms a stop.
func ServeVisitPipes(ctx context.Context, server Runtime, fresh bool, requests, replies *os.File) error {
	return withVisitPipes(ctx, requests, replies, func(p *visitPipes) error {
		if err := ServeVisits(ctx, server, fresh, p); err != nil {
			return err
		}
		return p.send('D')
	})
}

// DriveVisits owns the request writer and reply reader on the supervisor
// side. Compare the saved count before admitting traffic. On any error
// discard the pipes and reconcile the database before admitting more visits.
func DriveVisits(ctx context.Context, prior int64, app Visits, requests, replies *os.File) error {
	return withVisitPipes(ctx, replies, requests, func(p *visitPipes) error {
		p.total = prior
		if prior < 0 || app == nil || !p.expect('R') || expired(ctx) != nil || app.Ready(ctx, prior) != nil {
			return errors.New("visit readiness failed")
		}
		for {
			if err := expired(ctx); err != nil {
				return err
			}
			next, err := app.Next(ctx)
			if err != nil || expired(ctx) != nil {
				return errors.New("visit request failed")
			}
			if !next {
				if !p.shutdown() {
					return errors.New("visit shutdown unconfirmed")
				}
				return nil
			}
			if p.total == math.MaxInt64 {
				return errors.New("visit request failed")
			}
			if !p.visit() || expired(ctx) != nil || app.Reply(ctx, p.total) != nil {
				return errors.New("visit outcome uncertain")
			}
		}
	})
}

type visitPipes struct {
	in, out *os.File
	total   int64
}

func withVisitPipes(ctx context.Context, in, out *os.File, run func(*visitPipes) error) error {
	closeBoth := func() {
		if in != nil {
			in.Close()
		}
		if out != nil {
			out.Close()
		}
	}
	defer closeBoth()
	deadline, ok := ctx.Deadline()
	if !ok || in == nil || out == nil || in == out || in.SetReadDeadline(deadline) != nil || out.SetWriteDeadline(deadline) != nil {
		return errors.New("invalid visit pipes")
	}
	if err := expired(ctx); err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	if err := run(&visitPipes{in: in, out: out}); err != nil {
		return err
	}
	return expired(ctx)
}

func (p *visitPipes) shutdown() bool {
	return p.send('S') == nil && p.out.Close() == nil && p.expect('D') && p.end()
}

func (p *visitPipes) visit() bool {
	if p.send('V') != nil {
		return false
	}
	p.total++
	return p.expect('A')
}

func visitFrame(tag byte, total int64) []byte {
	var msg [9]byte
	msg[0] = tag
	binary.BigEndian.PutUint64(msg[1:], uint64(total))
	return msg[:]
}

func (p *visitPipes) send(tag byte) error {
	if _, err := p.out.Write(visitFrame(tag, p.total)); err != nil {
		return errors.New("visit pipe write failed")
	}
	return nil
}

func (p *visitPipes) receive() (byte, error) {
	var msg [9]byte
	if _, err := io.ReadFull(p.in, msg[:]); err != nil || binary.BigEndian.Uint64(msg[1:]) != uint64(p.total) {
		return 0, errors.New("invalid visit frame")
	}
	return msg[0], nil
}

func (p *visitPipes) expect(tag byte) bool {
	got, err := p.receive()
	return err == nil && got == tag
}

func (p *visitPipes) end() bool {
	var b [1]byte
	n, err := p.in.Read(b[:])
	return n == 0 && err == io.EOF
}

func (p *visitPipes) Ready(_ context.Context, total int64) error {
	p.total = total
	return p.send('R')
}

func (p *visitPipes) Next(context.Context) (bool, error) {
	tag, err := p.receive()
	if err != nil {
		return false, err
	}
	if tag == 'V' {
		return true, nil
	}
	if tag == 'S' && p.end() {
		return false, nil
	}
	return false, errors.New("unexpected visit request")
}

func (p *visitPipes) Reply(_ context.Context, total int64) error {
	p.total = total
	return p.send('A')
}
