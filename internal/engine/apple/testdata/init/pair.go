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
	"path/filepath"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func pairRecord(pair probe.PairDisk, previous bool) string {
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
	fresh := phase == probe.PairCreate
	if fresh {
		check(guest.VolumeA.Create())
		check(guest.VolumeB.Create())
		check(os.Mkdir(dir, 0700))
		syncDir("/volumes")
	} else {
		expect(dir+"/value", pairRecord(pair, true))
	}
	volumeLimits(fresh, "/volumes/a", "/volumes/b")
	stage(dir, pairRecord(pair, false))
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
	return awaitPaired(s, budget, v, fresh, func(ready *os.File) (*guest.Child, *[3]*guest.Probe, error) {
		return start(budget, ready, fresh)
	})
}

// startPairedReads starts the job that can read its saved value repeatedly. Its
// write pipe is closed before anybody can use the job.
func startPairedReads(s *guest.Supervisor, budget guest.Budget, v guest.Volume) pairedJob {
	start := s.StartRestoredProbe
	if v == guest.VolumeB {
		start = s.StartSecondRestoredProbe
	} else if v != guest.VolumeA {
		panic("unknown checkout")
	}
	return awaitPaired(s, budget, v, false, func(ready *os.File) (*guest.Child, *[3]*guest.Probe, error) {
		return start(budget, ready)
	})
}

// awaitPaired requires a ready job with its own identity and an exclusive lease.
func awaitPaired(s *guest.Supervisor, budget guest.Budget, v guest.Volume, fresh bool, start func(ready *os.File) (*guest.Child, *[3]*guest.Probe, error)) pairedJob {
	r, w, err := os.Pipe()
	check(err)
	defer r.Close()
	c, pipes, err := start(w)
	check(w.Close())
	check(err)
	check(r.SetReadDeadline(time.Now().Add(time.Second)))
	var ready [1]byte
	_, err = io.ReadFull(r, ready[:])
	check(err)
	if ready[0] != 1 || c.UID != 2_000_000+uint32(v) || !apiExecutable(c.PID) {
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

func (j pairedJob) readSaved(ctx context.Context, token string, digest [32]byte) ([]byte, error) {
	reply, err := j.read.Exchange(ctx, token)
	if err != nil {
		return nil, err
	}
	if len(reply) != 69 || string(reply[:37]) != "api:"+token+":" || sha256.Sum256(reply[37:]) != digest {
		return nil, errors.New("wrong paired application value")
	}
	return reply, nil
}

func (j pairedJob) verify(digest [32]byte) {
	_, err := j.readSaved(context.Background(), challenge(), digest)
	check(err)
}

func servePaired(ctx context.Context, link *relay.Projects, owners probe.PairDisk, jobs [2]pairedJob) error {
	for i, job := range jobs {
		err := link.Respond(ctx, owners.Route(i), func(ctx context.Context, p []byte) ([]byte, error) {
			return job.readSaved(ctx, string(p), owners[i].Proof)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// Each job accepts more reads than the relay has calls, so its last frame is
// never due. The rest of them ends with the pipes of the job.
const _ = uint(guest.RestoredReads - relay.ProjectReads - 1)

// servePairedReads answers the fixed number of reads of each project and then
// returns nil. The host always asks for both projects in turn. It finishes the
// series itself before a shutdown, so a read that is missing here fails the boot.
func servePairedReads(ctx context.Context, link *relay.Projects, owners probe.PairDisk, jobs [2]pairedJob) error {
	for range relay.ProjectReads {
		if err := servePaired(ctx, link, owners, jobs); err != nil {
			return err
		}
	}
	return nil
}

// pairedReads holds what a boot with repeated reads may not change.
type pairedReads struct {
	owners probe.PairDisk
	jobs   [2]pairedJob
	saved  [2]os.FileInfo
}

func newPairedReads(owners probe.PairDisk, jobs [2]pairedJob) *pairedReads {
	p := &pairedReads{owners: owners, jobs: jobs}
	for i, path := range pairValues {
		info, err := os.Lstat(path)
		check(err)
		p.saved[i] = info
	}
	return p
}

// verify runs after both jobs have been reaped and before the unmount.
func (p *pairedReads) verify() {
	expect("/volumes/pair/value", pairRecord(p.owners, false))
	for i, path := range pairValues {
		old := p.saved[i]
		now, err := os.Lstat(path)
		check(err)
		if !os.SameFile(old, now) || now.Size() != 32 || now.ModTime() != old.ModTime() || now.Sys().(*syscall.Stat_t).Ctim != old.Sys().(*syscall.Stat_t).Ctim {
			panic("paired read changed the saved file")
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(path), "pending")); !os.IsNotExist(err) {
			panic("paired read staged a write")
		}
		// The supervisor closed the pipes with the job, so no spare read is left.
		if _, err := p.jobs[i].read.Exchange(context.Background(), challenge()); err == nil {
			panic("paired read outlived its job")
		}
	}
}

// Hold the old namespace open so the kernel cannot reuse its inode.
// The survivor must answer on its original pipe before the restart.
func restartPaired(s *guest.Supervisor, budget guest.Budget, volume guest.Volume, old, survivor pairedJob, request func()) pairedJob {
	ns, err := os.Open(userNS(old.child))
	check(err)
	defer ns.Close()
	before, err := ns.Stat()
	check(err)
	killAPI(s, old.child)
	if s.Running() != 1 || !apiExecutable(survivor.child.PID) {
		panic("lost surviving checkout")
	}
	request()
	next := startPaired(s, budget, volume, false)
	after, err := os.Stat(userNS(next.child))
	check(err)
	if next.child.PID == old.child.PID || next.child.UID != old.child.UID || os.SameFile(before, after) {
		panic("unexpected checkout replacement")
	}
	assertPeers(next.child, survivor.child)
	return next
}

func exercisePair(s *guest.Supervisor, budget guest.Budget, p probe.PairDisk, phase string) [2]pairedJob {
	if probe.Warms(phase) {
		a := startPairedReads(s, budget, guest.VolumeA)
		b := startPairedReads(s, budget, guest.VolumeB)
		assertPeers(a.child, b.child)
		return [2]pairedJob{a, b}
	}
	fresh := phase == probe.PairCreate
	a := startPaired(s, budget, guest.VolumeA, fresh)
	b := startPaired(s, budget, guest.VolumeB, fresh)
	assertPeers(a.child, b.child)
	if fresh {
		_, err := a.write.Exchange(context.Background(), string(p[0].Proof[:]))
		check(err)
		a = restartPaired(s, budget, guest.VolumeA, a, b, func() {
			_, err := b.write.Exchange(context.Background(), string(p[1].Proof[:]))
			check(err)
		})
		// The same second process must still handle its other request.
		_, err = b.read.Exchange(context.Background(), challenge())
		check(err)
		b = restartPaired(s, budget, guest.VolumeB, b, a, func() {
			a.verify(sha256.Sum256(p[0].Proof[:]))
		})
		b.verify(sha256.Sum256(p[1].Proof[:]))
	} else if phase == probe.PairResume {
		a.verify(p[0].Proof)
		b.verify(p[1].Proof)
	}
	return [2]pairedJob{a, b}
}

// Both streams withhold credit until their own application has answered.
// On withdrawal the surviving stream also waits for the remote cancel.
func serveConcurrent(parent context.Context, link *relay.Projects, owners probe.PairDisk, jobs [2]pairedJob, withdraw int) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	withdrawn := make(chan struct{})
	results := make(chan error, 2)
	for i, job := range jobs {
		go func() {
			var observed bool
			err := link.ServeExchange(ctx, owners.Route(i), func(call context.Context, token []byte, stream *relay.Stream) error {
				var body []byte
				err := stream.Receive(func(p []byte) error {
					if body != nil || string(p) != "read" {
						return relay.ErrProtocol
					}
					var err error
					body, err = job.readSaved(call, string(token), owners[i].Proof)
					return err
				})
				if i == withdraw {
					if body == nil || err != context.Canceled || call.Err() != context.Canceled || ctx.Err() != nil {
						return relay.ErrProtocol
					}
					observed = true
					close(withdrawn)
					return err
				}
				if err != nil {
					return err
				}
				if body == nil {
					return relay.ErrProtocol
				}
				if withdraw >= 0 {
					select {
					case <-withdrawn:
					case <-call.Done():
						return call.Err()
					}
				}
				if err := stream.Send(body); err != nil {
					return err
				}
				return stream.Finish()
			})
			if observed && err == context.Canceled {
				err = nil
			}
			results <- err
		}()
	}
	first := <-results
	if first != nil {
		cancel()
	}
	return errors.Join(first, <-results)
}
