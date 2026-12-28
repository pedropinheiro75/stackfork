//go:build enginevm

package apple

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

var errPairState = errors.New("guest pair preparation already used or changed")

// ServePair boots two prepared API samples together three times on one new
// private disk. The first boot stores one random value for each project, the
// second one checks both values, and the third one returns each of them for
// one visit to a private URL on the saved port of its project.
//
// The call takes both ports before it creates any state and holds them to the
// end. It then claims both preparations, and nothing here removes a claim. A
// failure after that also matches ErrPairAttempt. It writes both URLs to out
// in one Write, which must not block. It returns nil only after both verified
// replies, a clean end of every guest, the detached disk and both closed
// ports.
func ServePair(ctx context.Context, inputs [2]PairInput, bundle, kernel string, out io.Writer) error {
	return newPairTrial().run(ctx, inputs, bundle, kernel, out)
}

// ServePairIdle is ServePair with another third boot. It writes three URLs, one
// for each project and then a new one for the first project on the same port.
// After the first visit it lets that project sleep. The second visit gets its
// reply while the second project runs alone. Only the third visit wakes the
// first project, once and in the same guest, and its reply confirms the value
// from before the sleep. The call then stops that project and checks that the
// second one still runs before it shuts the guest down.
func ServePairIdle(ctx context.Context, inputs [2]PairInput, bundle, kernel string, out io.Writer) error {
	t := newPairTrial()
	t.idle = true
	return t.run(ctx, inputs, bundle, kernel, out)
}

// ServePairSave is ServePair without a client. It publishes no URL and opens no
// route, so both reserved ports close every connection. After the same three
// boots the host reads both values itself, once and in the order of the guest,
// with the checks of a visit around each read. The files and the receipt are the
// ones of ServePair, so every reader of a finished trial accepts them.
//
// It returns nil only after both verified reads, a clean end of every guest, the
// detached disk and both closed ports. A failure after the claims also matches
// ErrPairAttempt, and nothing here can finish, repeat or repair such a save.
func ServePairSave(ctx context.Context, inputs [2]PairInput, bundle, kernel string) error {
	t := newPairTrial()
	t.save = true
	return t.run(ctx, inputs, bundle, kernel, io.Discard)
}

// ServePairReopen verifies both values of a finished trial of either form once
// more. It checks every saved file, holds the journal lock to the end and boots
// one new guest on a private copy of the detached disk. The guest gets only the
// digests of the values. Each project returns its value for one visit to a new
// private URL on its saved port, in the same way as in ServePair.
//
// The call never attaches the saved disk and writes nothing under either
// preparation, whatever the outcome. The copy also gets the next generations,
// so no call continues another one. It returns nil only after both verified
// replies, a clean end of the guest, the detached and removed copy, both closed
// ports and a last check of the saved files.
func ServePairReopen(ctx context.Context, inputs [2]PairInput, bundle, kernel string, out io.Writer) error {
	return newPairTrial().reopen(ctx, inputs, bundle, kernel, out)
}

type pairTrial struct {
	limit, visits time.Duration
	power         func() (powerState, error)
	reserve       func(forward.Service, int) (pairPort, error)
	temp          string // gets the private copy of a reopen

	idle  bool          // the third boot is PairIdle
	save  bool          // the third boot has no visits, never together with idle
	quiet time.Duration // the time without a visit before the sleep

	// Only a warm session uses these. A guest waits this long for another visit
	// and takes none once its launcher is older than life.
	lease, life time.Duration
}

func newPairTrial() pairTrial {
	return pairTrial{
		limit: pairLimit, visits: pairVisitLimit, power: macPower, reserve: reservePairPort, temp: "/private/tmp",
		quiet: pairQuiet, lease: pairWarmIdle, life: pairWarmLife,
	}
}

func (t pairTrial) run(ctx context.Context, inputs [2]PairInput, bundle, kernel string, out io.Writer) (result error) {
	ctx, cancel := context.WithTimeout(ctx, t.limit)
	defer cancel()
	p, err := readPair(inputs)
	if err != nil {
		return err
	}
	if kernel == "" {
		return errBootFile
	}
	if !p.apart(bundle, kernel) {
		return composeplan.ErrIdentity
	}
	if err := p.private(); err != nil {
		return err
	}
	// Refuse used preparations before touching the ports. The exclusive
	// creations below remain the final check.
	if !p.holds() {
		return errPairState
	}
	if err := CheckBundle(bundle, kernel); err != nil {
		return err
	}
	blank, err := blankTemplate(bundle)
	if err != nil {
		return err
	}

	claimed := false
	defer func() {
		if claimed && result != nil {
			result = errors.Join(ErrPairAttempt, result)
		}
	}()
	ports, work, release, err := t.hold(ctx, p)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, release()) }()
	if err := p.private(); err != nil {
		return err
	}
	if !p.unused() {
		return errPairState
	}
	if err := work.Err(); err != nil {
		return err
	}

	journal := p.path(0, pairState)
	if err := os.Mkdir(journal, 0700); err != nil {
		return err
	}
	claimed = true
	claim, err := p.claim(journal)
	if err != nil {
		return err
	}
	store, err := recovery.Open(journal)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close()) }()
	var records [2]recovery.Record
	for i := range records {
		records[i], err = store.Create(recovery.Key{Project: p.owner(i), Volume: uint32(i + 1)})
		if err != nil {
			return err
		}
	}
	save := func(next recovery.Phase) error {
		for i, record := range records {
			saved, err := store.Update(record, next)
			if err != nil {
				return err
			}
			records[i] = saved
		}
		return nil
	}
	defer func() {
		if result == nil {
			return
		}
		// The launcher has exited. Without the receipt a stop confirms nothing.
		for _, record := range records {
			switch record.Phase {
			case recovery.Starting, recovery.Ready, recovery.Sleeping:
				_, err := store.Update(record, recovery.Stopped)
				result = errors.Join(result, err)
			}
		}
	}()
	current := func() error {
		if err := p.current(); err != nil {
			return err
		}
		if err := p.private(journal); err != nil {
			return err
		}
		if !p.holds(pairState) {
			return errPairState
		}
		if err := claim.current(); err != nil {
			return err
		}
		for _, record := range records {
			if saved, err := store.Load(record.Key); err != nil || saved != record {
				return errors.Join(recovery.ErrStale, err)
			}
		}
		return nil
	}

	disk, err := newStatusDisk(work, filepath.Join(bundle, "blank.img"), journal, blank)
	if err != nil {
		return err
	}
	var owners probe.PairDisk
	for i := range owners {
		owners[i].Project, owners[i].Volume = p.owner(i), uint32(i+1)
		copy(owners[i].Proof[:], newTrialToken())
	}
	last := probe.PairHTTP
	if t.idle {
		last = probe.PairIdle
	}
	for _, phase := range []string{probe.PairCreate, probe.PairResume, last} {
		if err := current(); err != nil {
			return err
		}
		if err := save(recovery.Starting); err != nil {
			return err
		}
		for i := range owners {
			if phase == probe.PairResume {
				// Keep only the digests from here on. The guest gets nothing else.
				owners[i].Proof = sha256.Sum256(owners[i].Proof[:])
			}
			owners[i].Generation = records[i].Generation
		}
		launch := pairLaunch{
			phase: phase, owners: owners, disk: disk, bundle: bundle, kernel: kernel,
			power: t.power, current: current, save: save, visits: t.visits,
		}
		if phase == last {
			server := pairServer{ports: ports, current: current, out: out}
			for i := range server.routes {
				server.routes[i] = forward.Route{Service: p.service(i), Generation: records[i].Generation}
			}
			switch {
			case t.idle:
				idle := &pairIdleServer{pairServer: server, store: store, records: &records, quiet: t.quiet, startup: pairWakeLimit}
				launch.idle = idle.serve
			case t.save:
				// This uses neither the routes nor the output.
				launch.serve = server.readBoth
			default:
				launch.serve = server.serve
			}
		}
		stored, err := launch.run(work, filepath.Join(journal, "boot"))
		if err != nil {
			return err
		}
		// Each boot saves both generations. The same bytes would mean that the
		// guest never used this disk.
		if stored == disk.start {
			return recovery.ErrInvalid
		}
		disk.start = stored
	}

	// Any listener failure up to here must prevent the receipt, even one that
	// came too late to interrupt the work.
	if err := release(); err != nil {
		return err
	}
	if err := errors.Join(current(), ctx.Err()); err != nil {
		return err
	}
	var generations [2]uint64
	var values [2][32]byte
	for i, record := range records {
		generations[i], values[i] = record.Generation, owners[i].Proof
	}
	return state.WritePrivate(filepath.Join(journal, pairJournal(t.idle)[1]), p.receipt(t.idle, generations, values, disk.start))
}

func (t pairTrial) reopen(ctx context.Context, inputs [2]PairInput, bundle, kernel string, out io.Writer) error {
	return t.serveSaved(ctx, inputs, bundle, kernel, out, func(ctx context.Context, source *pairSource, server *pairServer) error {
		return t.readCopy(ctx, source, bundle, kernel, server.serve)
	})
}

// serveSaved holds the journal and both ports of a finished trial while serve
// runs. It checks the saved files before and after that. The server has the
// routes of every copy, because all copies start from the same generations.
func (t pairTrial) serveSaved(ctx context.Context, inputs [2]PairInput, bundle, kernel string, out io.Writer, serve func(ctx context.Context, source *pairSource, server *pairServer) error) (result error) {
	ctx, cancel := context.WithTimeout(ctx, t.limit)
	defer cancel()
	p, err := readPair(inputs)
	if err != nil {
		return err
	}
	if kernel == "" {
		return errBootFile
	}
	if !p.apart(bundle, kernel) {
		return composeplan.ErrIdentity
	}
	if err := CheckBundle(bundle, kernel); err != nil {
		return err
	}
	source, err := openPairSource(ctx, p)
	if err != nil {
		return err
	}
	// This runs last, after both ports have closed.
	defer func() { result = errors.Join(result, source.close()) }()
	ports, work, release, err := t.hold(ctx, p)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, release()) }()
	// The files may have changed while the ports were taken.
	if err := source.check(work); err != nil {
		return err
	}
	server := &pairServer{ports: ports, current: func() error { return source.check(work) }, out: out}
	for i, generation := range pairGenerations(source.saved.idle) {
		server.routes[i] = forward.Route{Service: p.service(i), Generation: generation + 1}
	}
	if err := serve(work, source, server); err != nil {
		return err
	}
	if err := release(); err != nil {
		return err
	}
	return source.check(ctx)
}

// readCopy boots one private copy of the saved disk. serve must read both values
// once, in the order of the guest. The copy is gone on return in every case.
func (t pairTrial) readCopy(ctx context.Context, source *pairSource, bundle, kernel string, serve func(ctx context.Context, read func(ctx context.Context, i int) error) error) error {
	phase := probe.PairReopen
	if source.saved.idle {
		phase = probe.PairReopenIdle
	}
	return t.bootCopy(ctx, source, pairLaunch{phase: phase, bundle: bundle, kernel: kernel, serve: serve})
}

// bootCopy runs one launch on a private copy of the saved disk. The caller sets
// the phase, the boot files and what uses the guest. The copy is gone on return
// in every case.
func (t pairTrial) bootCopy(ctx context.Context, source *pairSource, launch pairLaunch) (result error) {
	// The process ID tells a leftover copy apart from one still in use.
	dir, err := os.MkdirTemp(t.temp, fmt.Sprintf("sf-reopen-%d-", os.Getpid()))
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(dir)) }()
	p, saved := source.pair, source.saved
	launch.disk, err = newStatusDisk(ctx, filepath.Join(p.path(0, pairState), pairDiskFile), dir, saved.disk)
	if err != nil {
		return err
	}
	owners := &launch.owners
	for i, generation := range pairGenerations(saved.idle) {
		// The guest requires the saved generations on the disk and moves the
		// copy to these ones.
		owners[i].Project, owners[i].Volume = p.owner(i), uint32(i+1)
		owners[i].Generation, owners[i].Proof = generation+1, saved.values[i]
	}
	launch.power, launch.visits, launch.life = t.power, t.visits, t.life
	launch.current = func() error { return source.check(ctx) }
	// The journal describes the saved disk, which stays stopped.
	launch.save = func(recovery.Phase) error { return nil }
	stored, err := launch.run(ctx, filepath.Join(dir, "boot"))
	if err != nil {
		return err
	}
	// The boot saves both generations. The same bytes would mean that the guest
	// never used this copy.
	if stored == saved.disk {
		return recovery.ErrInvalid
	}
	return nil
}

// private requires that both state directories, both project directories and
// the others still belong to this account alone. The checks of the files in
// them do not notice another owner or mode of the directory.
func (p preparedPair) private(others ...string) error {
	dirs := append([]string{p.inputs[0].State, p.path(0, ""), p.inputs[1].State, p.path(1, "")}, others...)
	for _, dir := range dirs {
		if err := checkPrivateDir(dir); err != nil {
			return err
		}
	}
	return nil
}

// take reserves both saved ports or none. Without a route the listeners close
// every connection.
func (t pairTrial) take(p preparedPair) ([2]pairPort, error) {
	first, err := t.reserve(p.service(0), p.port(0))
	if err != nil {
		return [2]pairPort{}, err
	}
	second, err := t.reserve(p.service(1), p.port(1))
	if err != nil {
		return [2]pairPort{}, errors.Join(err, first.Close(context.Background()))
	}
	return [2]pairPort{first, second}, nil
}

// hold takes both saved ports for the rest of the call. work ends with ctx, with
// a listener failure or with release. release closes both ports once and
// returns every error of the listeners.
func (t pairTrial) hold(ctx context.Context, p preparedPair) (ports [2]pairPort, work context.Context, release func() error, err error) {
	ports, err = t.take(p)
	if err != nil {
		return ports, nil, nil, err
	}
	// A listener failure frees its port, so it must interrupt the work.
	work, interrupt := context.WithCancel(ctx)
	waited := make(chan error, len(ports))
	for _, port := range ports {
		go func() {
			err := port.Wait()
			interrupt()
			waited <- err
		}()
	}
	// Close drains the handlers. They return as soon as it cancels them.
	release = sync.OnceValue(func() error {
		defer interrupt()
		var err error
		for _, port := range ports {
			err = errors.Join(err, port.Close(context.Background()))
		}
		for range ports {
			err = errors.Join(err, <-waited)
		}
		return err
	})
	return ports, work, release, nil
}

// pairClaim is the same private text in the journal and under the second
// preparation. It names both manifests and one random trial, so neither
// preparation can belong to another pair at the same time.
type pairClaim struct {
	text  string
	paths [2]string
	files [2]os.FileInfo
}

// claim fails if either file exists. It never removes the first one after a
// failure on the second, because the journal is already used.
func (p preparedPair) claim(journal string) (pairClaim, error) {
	c := pairClaim{
		text:  p.claimText(newTrialToken()),
		paths: [2]string{filepath.Join(journal, pairClaimFile), p.path(1, pairState)},
	}
	for i, path := range c.paths {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return pairClaim{}, err
		}
		_, err = file.WriteString(c.text)
		if err == nil {
			err = file.Sync()
		}
		info, statErr := file.Stat()
		if err := errors.Join(err, statErr, file.Close()); err != nil {
			return pairClaim{}, err
		}
		c.files[i] = info
	}
	return c, nil
}

// current requires the same two files with the same text.
func (c pairClaim) current() error {
	for i, path := range c.paths {
		text, err := trialFile(path, true)
		if err != nil || string(text) != c.text {
			return errPairState
		}
		if info, err := os.Lstat(path); err != nil || !os.SameFile(c.files[i], info) {
			return errPairState
		}
	}
	return nil
}
