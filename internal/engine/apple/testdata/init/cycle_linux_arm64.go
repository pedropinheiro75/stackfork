package main

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

type transition struct {
	sampled     bool // set by the supervisor before closing done on sleep or stop
	wake        bool
	peer        bool
	interrupted bool
	done        chan struct{}
}

// Only the supervisor loop may signal or reap a job.
func killAPI(s *guest.Supervisor, api *guest.Child) {
	if s.Running() != 2 || !apiExecutable(api.PID) {
		panic("missing API before retirement")
	}
	signalAndReap(s, api, syscall.SIGKILL)
	if api.Status.Signal() != syscall.SIGKILL {
		panic("unexpected API exit")
	}
}

func signalAndReap(s *guest.Supervisor, child *guest.Child, signal syscall.Signal) {
	before := s.Running()
	check(syscall.Kill(child.PID, signal))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for s.Running() == before {
		select {
		case <-s.Changed():
			_, err := s.Reap(ctx)
			check(err)
		case <-ctx.Done():
			panic("job retirement timed out")
		}
	}
	if s.Running() != before-1 {
		panic("unexpected job count after retirement")
	}
}

// The HTTP bridge keeps its listener but must have no pipes left to the old process.
func retireAPI(s *guest.Supervisor, api *guest.Child, slots *apiSlots, readOnly bool) {
	killAPI(s, api)
	unused := 1
	if readOnly {
		unused = 0
	}
	if len(slots[0]) != 0 || len(slots[1]) != unused {
		panic("unexpected API retirement")
	}
	// Reap closed both pipes. Drop the unused slot before a new launch.
	if !readOnly {
		<-slots[1]
	}
}

func (s *service) cycle(ctx context.Context, link *relay.Projects, launch probe.Launch, changes chan<- *transition, phase string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	asleep, answered := make(chan struct{}), make(chan struct{})
	peer := make(chan error, 1)
	go func() {
		err := s.first.peerReads(ctx, link, launch, changes, asleep, answered)
		if err != nil {
			cancel()
		}
		peer <- err
	}()
	err := s.primaryCycle(ctx, link, launch, changes, asleep, answered, phase)
	if err != nil {
		cancel()
	}
	return errors.Join(err, <-peer, s.close(), s.first.close())
}

func (s *service) peerReads(ctx context.Context, link *relay.Projects, launch probe.Launch, changes chan<- *transition, asleep, answered chan struct{}) error {
	r := launch.Peer
	defer s.closeUnused()
	for i, fd := range s.extra {
		s.extra[i] = -1
		file := os.NewFile(uintptr(fd), "peer")
		err := link.Respond(ctx, r, func(ctx context.Context, p []byte) ([]byte, error) {
			if i == 1 {
				// Sleep cannot finish until this peer reply has crossed the relay.
				select {
				case <-asleep:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return s.cycleGET(ctx, r, launch.Primary, file, "/peer/", p)
		})
		if err = errors.Join(err, file.Close()); err != nil {
			return err
		}
		if i == 1 {
			close(answered)
		}
	}
	select {
	case job := <-s.peer:
		if _, err := job.Exchange(ctx, ""); err != os.ErrClosed {
			return errors.New("peer accepted an extra request")
		}
	default:
		return errors.New("missing peer pipe")
	}
	stop := &transition{peer: true}
	return link.Respond(ctx, r, stop.handler("stop", changes, nil, nil))
}

func (s *service) cycleGET(ctx context.Context, r, other relay.Route, file *os.File, path string, p []byte) ([]byte, error) {
	if len(p) != 32 {
		return nil, relay.ErrProtocol
	}
	if _, err := hex.DecodeString(string(p)); err != nil {
		return nil, relay.ErrProtocol
	}
	if c, err := s.connect(other, file); err != errDestination {
		if c != nil {
			c.Close()
		}
		return nil, errors.New("crossed project route")
	}
	return s.get(ctx, r, file, path+string(p))
}

func (s *service) primaryCycle(ctx context.Context, link *relay.Projects, launch probe.Launch, changes chan<- *transition, asleep, answered chan struct{}, phase string) error {
	defer s.closeUnused()
	r := launch.Primary
	for i, fd := range s.extra {
		if i == 1 {
			r.Generation++
			wake := new(transition)
			if err := link.Respond(ctx, r, wake.handler("wake", changes, nil, nil)); err != nil {
				return err
			}
			var next probe.Destination
			var err error
			if phase == probe.RetryPhase {
				if !wake.interrupted {
					return relay.ErrProtocol
				}
				r.Generation++
				again := new(transition)
				if err := link.Respond(ctx, r, again.handler("wake", changes, nil, nil)); err != nil {
					return err
				}
				if again.interrupted {
					return relay.ErrProtocol
				}
				next, err = launch.RetryDestination(phase, r)
			} else {
				if wake.interrupted {
					return nil
				}
				next, err = launch.Destination(r)
			}
			if err != nil {
				return err
			}
			s.destination = next
		}
		s.extra[i] = -1
		file := os.NewFile(uintptr(fd), "api")
		err := link.Respond(ctx, r, func(ctx context.Context, p []byte) ([]byte, error) {
			if i == 1 && s.readWake {
				return s.cycleGET(ctx, r, launch.Peer, file, "/job/2/", p)
			}
			return s.cycleGET(ctx, r, launch.Peer, file, "/job/1/", p)
		})
		if err = errors.Join(err, file.Close()); err != nil {
			return err
		}
		if i == 0 {
			err = link.Respond(ctx, r, new(transition).handler("sleep", changes, asleep, answered))
		} else {
			err = link.Respond(ctx, r, new(transition).handler("stop", changes, nil, nil))
		}
		if err != nil {
			return err
		}
		s.destination = probe.Destination{}
	}
	return nil
}

func (s *service) closeUnused() {
	for _, fd := range s.extra {
		if fd >= 0 {
			syscall.Close(fd)
		}
	}
}

func (change *transition) handler(want string, changes chan<- *transition, asleep, answered chan struct{}) func(context.Context, []byte) ([]byte, error) {
	return func(ctx context.Context, p []byte) ([]byte, error) {
		if string(p) != want {
			return nil, relay.ErrProtocol
		}
		change.wake = want == "wake"
		change.done = make(chan struct{})
		select {
		case changes <- change:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-change.done:
			if !change.peer && !change.wake && !change.sampled {
				return nil, relay.ErrProtocol
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if change.interrupted {
			return []byte("interrupted"), nil
		}
		if asleep != nil {
			close(asleep)
			select {
			case <-answered:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return p, nil
	}
}
