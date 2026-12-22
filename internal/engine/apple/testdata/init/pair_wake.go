package main

import (
	"context"
	"os"
	"path/filepath"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// PID 1 owns the job table. A transition's completion publishes any
// replacement to the relay goroutine before it can read the new pipe.
type pairCycle struct {
	target         int
	owners         probe.PairDisk
	jobs           *[2]pairedJob
	namespace      *os.File
	saved          [2]os.FileInfo
	awake, stopped bool
}

var pairValues = [2]string{"/volumes/a/value", "/volumes/b/value"}

func newPairCycle(target int, owners probe.PairDisk, jobs *[2]pairedJob) *pairCycle {
	c := &pairCycle{target: target, owners: owners, jobs: jobs}
	for i, path := range pairValues {
		info, err := os.Lstat(path)
		check(err)
		c.saved[i] = info
	}
	return c
}

func (c *pairCycle) retire(s *guest.Supervisor) {
	job := c.jobs[c.target]
	if !c.awake {
		f, err := os.Open(userNS(job.child))
		check(err)
		c.namespace = f
	} else {
		c.stopped = true
	}
	killAPI(s, job.child)
}

func (c *pairCycle) wake(s *guest.Supervisor, budget guest.Budget) *guest.Child {
	if c.awake || c.namespace == nil || s.Running() != 1 {
		panic("unexpected paired wake")
	}
	i := c.target
	old := c.jobs[i]
	before, err := c.namespace.Stat()
	check(err)
	const dir = "/volumes/pair"
	expect(dir+"/value", pairRecord(c.owners, false))
	c.owners[i].Generation++
	stage(dir, pairRecord(c.owners, false))
	commit(dir)
	next := startPaired(s, budget, guest.Volume(c.owners[i].Volume), false)
	after, err := os.Stat(userNS(next.child))
	check(err)
	check(c.namespace.Close())
	if os.SameFile(before, after) || old.child.PID == next.child.PID || old.child.UID != next.child.UID {
		panic("invalid paired wake")
	}
	assertPeers(next.child, c.jobs[1-i].child)
	c.jobs[i] = next
	c.awake = true
	return next.child
}

func (c *pairCycle) verify() {
	if !c.stopped {
		panic("missing manual stop")
	}
	expect("/volumes/pair/value", pairRecord(c.owners, false))
	for i, path := range pairValues {
		old := c.saved[i]
		now, err := os.Lstat(path)
		check(err)
		if !os.SameFile(old, now) || now.Size() != 32 || now.ModTime() != old.ModTime() || now.Sys().(*syscall.Stat_t).Ctim != old.Sys().(*syscall.Stat_t).Ctim {
			panic("paired wake changed the saved file")
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(path), "pending")); !os.IsNotExist(err) {
			panic("paired wake staged a write")
		}
	}
}

func servePairWake(ctx context.Context, link *relay.Projects, owners probe.PairDisk, jobs *[2]pairedJob, target int, changes chan<- *transition) error {
	read := func(i int) error {
		return link.Respond(ctx, owners.Route(i), func(call context.Context, p []byte) ([]byte, error) {
			return jobs[i].readSaved(call, string(p), owners[i].Proof)
		})
	}
	transitionCall := func(action string) error {
		return link.Respond(ctx, owners.Route(target), new(transition).handler(action, changes, nil, nil))
	}
	if err := read(target); err != nil {
		return err
	}
	if err := transitionCall("sleep"); err != nil {
		return err
	}
	if err := read(1 - target); err != nil {
		return err
	}
	owners[target].Generation++
	if err := transitionCall("wake"); err != nil {
		return err
	}
	if err := read(target); err != nil {
		return err
	}
	return transitionCall("stop")
}
