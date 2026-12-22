package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// Check both ordered project bindings and quota owners before either job
// starts. Only the supervisor can see the binding on the private disk.
func pairDisk(phase string) probe.PairDisk {
	data, err := os.ReadFile("/pair")
	check(err)
	check(os.Remove("/pair"))
	pair, err := probe.DecodePair(phase, data)
	check(err)
	mountDisk()
	const dir = "/volumes/pair"
	record := func(previous bool) string {
		var b []byte
		for _, item := range pair {
			b = append(b, item.Project[:]...)
			b = binary.BigEndian.AppendUint32(b, item.Volume)
			if previous {
				item.Generation--
			}
			b = binary.BigEndian.AppendUint64(b, item.Generation)
		}
		return string(b)
	}
	fresh := phase == probe.PairCreate
	if fresh {
		check(guest.VolumeA.Create())
		check(guest.VolumeB.Create())
		check(os.Mkdir(dir, 0700))
		syncDir("/volumes")
	} else {
		expect(dir+"/value", record(true))
	}
	volumeLimits(fresh, "/volumes/a", "/volumes/b")
	stage(dir, record(false))
	commit(dir)
	return pair
}

type pairedJob struct {
	child       *guest.Child
	write, read *guest.Probe
}

func challenge() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func startPaired(s *guest.Supervisor, budget guest.Budget, v guest.Volume, fresh bool) pairedJob {
	start := s.StartCheckoutProbe
	if v == guest.VolumeB {
		start = s.StartSecondCheckoutProbe
	} else if v != guest.VolumeA {
		panic("unknown checkout")
	}
	r, w, err := os.Pipe()
	check(err)
	defer r.Close()
	c, pipes, err := start(budget, w, fresh)
	check(w.Close())
	check(err)
	check(r.SetReadDeadline(time.Now().Add(time.Second)))
	var ready [1]byte
	_, err = io.ReadFull(r, ready[:])
	check(err)
	if ready[0] != 1 || !apiExecutable(c.PID) {
		panic("paired application not ready")
	}
	_, err = pipes[2].Exchange(context.Background(), challenge())
	check(err)
	if !fresh {
		closeWriteProbe(pipes[0])
	}
	if _, err := s.Start("forced", budget, os.Stdout, v); !errors.Is(err, syscall.EWOULDBLOCK) {
		panic("paired lease not exclusive")
	}
	return pairedJob{c, pipes[0], pipes[1]}
}

func (j pairedJob) verify(digest [32]byte) {
	token := challenge()
	reply, err := j.read.Exchange(context.Background(), token)
	check(err)
	if len(reply) != 69 || string(reply[:37]) != "api:"+token+":" || sha256.Sum256(reply[37:]) != digest {
		panic("wrong paired application value")
	}
}

func exercisePair(s *guest.Supervisor, budget guest.Budget, p probe.PairDisk, fresh bool) (*guest.Child, *guest.Child) {
	a := startPaired(s, budget, guest.VolumeA, fresh)
	b := startPaired(s, budget, guest.VolumeB, fresh)
	assertPeers(a.child, b.child)
	if fresh {
		_, err := a.write.Exchange(context.Background(), string(p[0].Proof[:]))
		check(err)
		killAPI(s, a.child)
		if s.Running() != 1 || !apiExecutable(b.child.PID) {
			panic("lost second checkout")
		}
		_, err = b.write.Exchange(context.Background(), string(p[1].Proof[:]))
		check(err)
		a = startPaired(s, budget, guest.VolumeA, false)
		assertPeers(a.child, b.child)
		a.verify(sha256.Sum256(p[0].Proof[:]))
		// The same second process must still handle its other request.
		_, err = b.read.Exchange(context.Background(), challenge())
		check(err)
	} else {
		a.verify(p[0].Proof)
		b.verify(p[1].Proof)
	}
	return a.child, b.child
}
