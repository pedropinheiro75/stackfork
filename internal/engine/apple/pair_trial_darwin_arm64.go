//go:build enginevm

package apple

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

// The files of the journal, next to one record for each volume and the disk.
const (
	pairClaimFile   = "claim"
	pairReceiptFile = "verified.json"

	// The idle trial has another name, so nobody can take one for the other.
	pairIdleReceiptFile = "idle-verified.json"
)

// pairReceipt is the last file of a finished trial. It says that the guest
// returned both values after the disk was detached twice, and that it then
// released this disk. It never spells out a value.
type pairReceipt struct {
	Version    int       `json:"version"`
	Manifests  [2]string `json:"manifest_sha256"`
	Values     [2]string `json:"value_sha256"`
	DiskSize   int64     `json:"disk_size"`
	DiskSHA256 string    `json:"disk_sha256"`
}

// pairIdleReceipt also has the last generation of each project. The first one
// slept and woke once in the third boot. The second one kept its generation.
type pairIdleReceipt struct {
	pairReceipt
	Generations [2]uint64 `json:"generations"`
}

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

type pairTrial struct {
	limit, visits time.Duration
	power         func() (powerState, error)
	reserve       func(forward.Service, int) (pairPort, error)

	idle  bool          // the third boot is PairIdle
	quiet time.Duration // the time without a visit before the sleep
}

func newPairTrial() pairTrial {
	return pairTrial{limit: pairLimit, visits: pairVisitLimit, power: macPower, reserve: reservePairPort, quiet: pairQuiet}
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
	ports, err := t.take(p)
	if err != nil {
		return err
	}
	// A listener failure frees its port, so it must interrupt the work.
	work, interrupt := context.WithCancel(ctx)
	defer interrupt()
	waited := make(chan error, len(ports))
	for _, port := range ports {
		go func() {
			err := port.Wait()
			interrupt()
			waited <- err
		}()
	}
	// Close drains the handlers. They return as soon as it cancels them.
	release := sync.OnceValue(func() error {
		var err error
		for _, port := range ports {
			err = errors.Join(err, port.Close(context.Background()))
		}
		for range ports {
			err = errors.Join(err, <-waited)
		}
		return err
	})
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
			if t.idle {
				idle := &pairIdleServer{pairServer: server, store: store, records: &records, quiet: t.quiet, startup: pairWakeLimit}
				launch.idle = idle.serve
			} else {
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
	receipt := pairReceipt{Version: 1, DiskSize: disk.start.Size, DiskSHA256: hex.EncodeToString(disk.start.SHA256[:])}
	for i, app := range p.apps {
		receipt.Manifests[i] = app.manifestHash
		receipt.Values[i] = hex.EncodeToString(owners[i].Proof[:])
	}
	if t.idle {
		idle := pairIdleReceipt{pairReceipt: receipt}
		for i, record := range records {
			idle.Generations[i] = record.Generation
		}
		return state.WritePrivate(filepath.Join(journal, pairIdleReceiptFile), idle)
	}
	return state.WritePrivate(filepath.Join(journal, pairReceiptFile), receipt)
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
		text:  fmt.Sprintf("stackfork/pair-claim/v1\n%s\n%s\n%s\n", p.apps[0].manifestHash, p.apps[1].manifestHash, newTrialToken()),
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
