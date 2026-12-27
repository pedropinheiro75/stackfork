//go:build enginevm

package apple

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

// Each turn has a fresh challenge. Only the first boot of the disk trial permits
// PUT. All reads on a warm boot share the second slot in order.
type probeReads struct {
	generation   uint64 // nonzero only on renewable shared reads without a receipt
	renew        atomic.Bool
	current      func() error
	addr         string
	readPath     string
	write        bool
	rehearse     bool
	warm         bool
	warmReady    atomic.Bool
	session      atomic.Bool
	offer        atomic.Pointer[readOffer]
	initial      string
	previous     string
	previousHash string
	demand       chan recovery.Record
	tokens       [2]string
	published    atomic.Bool
	peerClose    bool // set for the whole trial when its owner plans a checkpoint
	used         [2]atomic.Bool
	results      chan error
}

func (r *probeReads) serve(ctx context.Context, g *wake.Gate, route forward.Route, c net.Conn) {
	limit := 3 * time.Second
	if r.demand != nil {
		limit = 15 * time.Second
	}
	deadline := time.Now().Add(limit)
	if !r.published.Load() || c.SetDeadline(deadline) != nil {
		return
	}
	input := bufio.NewReader(io.LimitReader(c, 4096))
	req, err := http.ReadRequest(input)
	if err != nil {
		return
	}
	defer req.Body.Close()
	// Only a client that sent one request without a body can get time to close.
	mayWait := r.peerClose && req.Body == http.NoBody && input.Buffered() == 0
	i, status, turn := r.admit(req)
	var header string
	if turn != "" {
		header = "Stackfork-Read: " + turn + "\r\n"
	}
	if status == http.StatusNoContent {
		// Only HEAD gets a 204. It owns no turn, so this wait holds nothing back.
		reply := fmt.Appendf(nil, "HTTP/1.1 204 No Content\r\n%sCache-Control: no-store\r\nConnection: close\r\n\r\n", header)
		if n, err := c.Write(reply); mayWait && err == nil && n == len(reply) {
			awaitPeerClose(ctx, c, deadline)
		}
		return
	}
	if status != http.StatusOK {
		fmt.Fprintf(c, "HTTP/1.1 %d %s\r\n%sCache-Control: no-store\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", status, http.StatusText(status), header)
		return
	}
	if choice := continuationChoice(req, turn); i == 0 && r.generation >= 3 && choice != "" {
		r.renew.Store(choice == continuationPreference)
		r.session.Store(true)
		header += "Preference-Applied: " + choice + "\r\n"
	} else if turn == "first" && preferSession(req) {
		r.session.Store(true)
		header += "Preference-Applied: " + readPreference + "\r\n"
	}
	payload := r.tokens[i]
	if r.warm && i == 1 && r.session.Load() {
		payload = newTrialToken()
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, readTimeout)
		defer cancel()
		deadline = time.Now().Add(readTimeout)
		if err := c.SetDeadline(deadline); err != nil {
			r.results <- err
			return
		}
	}
	if r.write && i == 0 && r.initial != "" {
		payload = r.initial
	}
	want := "api:" + payload
	if r.demand != nil && (!r.warm || i == 0) {
		start, first, err := g.Join(ctx)
		if err != nil || !first {
			return
		}
		r.demand <- start
	}
	if r.previous != "" {
		want += ":" + r.previous
	}
	complete := false
	err = g.DispatchService(ctx, func(call context.Context, ready recovery.Record, link *relay.Link) error {
		if ready.Project != route.Project || ready.Generation != route.Generation || ready.Volume != 1 || route.Slot != 1 {
			return forward.ErrRoute
		}
		if err := r.current(); err != nil {
			return err
		}
		slot := byte(i + 1)
		if r.warm {
			slot = 2
		}
		body, err := link.Call(call, slot, []byte(payload))
		if err != nil || !r.matches(body, want) {
			return relay.ErrProtocol
		}
		reply := fmt.Appendf(nil, "HTTP/1.1 200 OK\r\n%sCache-Control: no-store\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", header, len(body), body)
		n, err := c.Write(reply)
		complete = err == nil && n == len(reply)
		return err
	})
	r.results <- err
	// The dispatch is over and its result is out. Nothing below can change
	// the outcome or keep the gate busy.
	if mayWait && err == nil && complete {
		awaitPeerClose(ctx, c, deadline)
	}
}

const peerCloseWait = 20 * time.Millisecond

// The side that closes first keeps the connection in TIME_WAIT. On the service
// port that blocks an exclusive bind after a planned exit. Give a client with a
// complete reply one short chance to close first. Any result of the read ends
// the wait, and the caller then closes as usual.
func awaitPeerClose(ctx context.Context, c net.Conn, deadline time.Time) {
	until := time.Now().Add(peerCloseWait)
	if deadline.Before(until) {
		until = deadline
	}
	if ctx.Err() != nil || c.SetReadDeadline(until) != nil {
		return
	}
	var b [1]byte
	_, _ = c.Read(b[:])
}

// Select exactly one turn before competing for it. A caller that loses
// the cold read cannot fall through to a newly opened warm turn.
func (r *probeReads) sharedSlot(req *http.Request) int {
	if r.readPath == "" || r.write || req.Body != http.NoBody || req.Host != r.addr || req.RequestURI != "/"+r.readPath {
		return -1
	}
	i := 1
	if r.warm && !r.warmReady.Load() {
		i = 0
	}
	if r.tokens[i] == "" {
		return -1
	}
	return i
}

func (r *probeReads) turn(i int) string {
	if !r.warm {
		return "final"
	}
	if i == 0 {
		if r.generation > 3 {
			return fmt.Sprintf("next-%d", r.generation)
		}
		return "first"
	}
	return "warm"
}

// Only a 200 result owns a slot. A client can echo the turn it saw on
// HEAD so a late warm request cannot spend the next wake.
func (r *probeReads) admit(req *http.Request) (slot, status int, turn string) {
	if r.readPath != "" {
		offer := r.offer.Load()
		i := r.sharedSlot(req)
		if i < 0 || req.Method != http.MethodHead && req.Method != http.MethodGet {
			return -1, http.StatusNotFound, ""
		}
		if offer != nil {
			return offer.admit(req)
		}
		turn = r.turn(i)
		if req.Method == http.MethodHead {
			if !r.used[i].Load() {
				return -1, http.StatusNoContent, turn
			}
		} else {
			want := req.Header.Values("Stackfork-Read")
			if r.generation > 3 && r.warm && continuationChoice(req, turn) == "" {
				return -1, http.StatusConflict, ""
			}
			required := !r.warm && r.session.Load()
			if (required || len(want) != 0) && (len(want) != 1 || want[0] != turn) {
				return -1, http.StatusConflict, ""
			}
			if r.used[i].CompareAndSwap(false, true) {
				return i, http.StatusOK, turn
			}
		}
		if !r.warm {
			return -1, http.StatusGone, ""
		}
		if req.Method == http.MethodHead {
			return -1, http.StatusNoContent, "busy"
		}
		return -1, http.StatusServiceUnavailable, "busy"
	}
	if req.Body != http.NoBody || req.Host != r.addr {
		return -1, http.StatusNotFound, ""
	}
	for i, token := range r.tokens {
		method := http.MethodGet
		if r.write && i == 0 {
			method = http.MethodPut
		}
		if r.warm && i == 1 && !r.warmReady.Load() {
			continue
		}
		if token != "" && req.Method == method && req.RequestURI == "/"+token && r.used[i].CompareAndSwap(false, true) {
			return i, http.StatusOK, ""
		}
	}
	return -1, http.StatusNotFound, ""
}

func newTrialToken() string {
	var token [16]byte
	rand.Read(token[:])
	return hex.EncodeToString(token[:])
}

func (r *probeReads) publish(out io.Writer) error {
	for i := range r.tokens {
		if (r.previous != "" || r.previousHash != "") && !r.warm && i == 0 {
			continue
		}
		r.tokens[i] = newTrialToken()
	}
	r.published.Store(true)
	if r.readPath != "" {
		if r.warm && r.generation <= 3 {
			_, err := fmt.Fprintf(out, "http://%s/%s\n", r.addr, r.readPath)
			return err
		}
		_, err := fmt.Fprintln(out, "sleeping")
		return err
	}
	for i, token := range r.tokens {
		if token == "" || r.warm && i == 1 {
			continue
		}
		if _, err := fmt.Fprintf(out, "http://%s/%s\n", r.addr, token); err != nil {
			return err
		}
	}
	return nil
}

const trialQuiet = time.Second

// Expiry and the handler compete for the same read turn. If the
// handler won, it owns the turn even before Dispatch increments active.
func (r *probeReads) awaitReply(ctx context.Context, done <-chan struct{}, optional bool) (idle bool, err error) {
	var expiry <-chan time.Time
	if optional {
		expiry = time.After(trialQuiet)
	}
	return r.waitForRead(ctx, done, &r.used[1], expiry)
}

func (r *probeReads) waitForRead(ctx context.Context, done <-chan struct{}, used *atomic.Bool, expiry <-chan time.Time) (bool, error) {
	for {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-done:
			return false, context.Canceled
		case err := <-r.results:
			return false, err
		case <-expiry:
			if used.CompareAndSwap(false, true) {
				return true, nil
			}
			expiry = nil
		}
	}
}

func (r *probeReads) receive(ctx context.Context, g *wake.Gate, out io.Writer, autoIdle bool) (bool, error) {
	window, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for i, token := range r.tokens {
		if token == "" {
			continue
		}
		idle, err := r.awaitReply(window, g.Done(), autoIdle && r.warm && i == 1)
		if err != nil || idle {
			return idle, err
		}
		if r.warm && i == 0 {
			if r.terminal() {
				return false, nil
			}
			// Dispatch has returned and released the first relay turn.
			if r.session.Load() {
				return true, r.sessionReads(window, g.Done(), out)
			}
			r.warmReady.Store(true)
			if r.readPath != "" {
				if _, err := fmt.Fprintln(out, "warm"); err != nil {
					return false, err
				}
				continue
			}
			if _, err := fmt.Fprintf(out, "http://%s/%s\n", r.addr, r.tokens[1]); err != nil {
				return false, err
			}
		}
	}
	return false, nil
}

// ProbePrepared runs the fixed diskless API once on the prepared port.
// Its two URLs are valid only for this invocation. The journal belongs to
// this disposable preparation, separate from Docker intent and storage.
func ProbePrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer) error {
	return runPrepared(ctx, root, base, bundle, kernel, out, nil)
}

func runPrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer, request *cycleRequest) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := readPrepared(root, base)
	if err != nil {
		return err
	}
	cycle := request != nil
	var initial string
	if cycle && request.handoff != "" {
		initial, err = p.handoffValue(request.handoff)
		if err != nil {
			return err
		}
	}
	if err := CheckBundle(bundle, kernel); err != nil {
		return err
	}
	var disk *cycleDisk
	journalName := "guest-probe"
	if cycle {
		journalName = "guest-cycle"
		disk, err = blankDisk(bundle, p.manifest.Project)
		if err != nil {
			return err
		}
	}
	if err := p.current(root, base); err != nil {
		return err
	}
	service := forward.Service{Project: [32]byte{1}, Slot: 1}
	journal := filepath.Join(base, p.manifest.Project, journalName)
	var port *forward.Port
	host := p.manifest.Ports[0].Host
	if initial != "" {
		// Refuse an existing trial before waiting on old TCP connections.
		// Mkdir below remains the exclusive creation check.
		if _, err := os.Lstat(journal); !os.IsNotExist(err) {
			return recovery.ErrInvalid
		}
		wait, cancel := context.WithTimeout(ctx, 90*time.Second)
		port, err = forward.Reclaim(wait, service, host, func() error { return p.current(root, base) })
		cancel()
	} else {
		port, err = forward.Reserve(service, host)
	}
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, port.Close(context.Background())) }()
	if err := p.current(root, base); err != nil {
		return err
	}

	// The pinned init has one local service and volume. Scope that fixed
	// identity to the checked project. Never recreate a missing record.
	err = os.Mkdir(journal, 0700)
	fresh := err == nil
	if !fresh && (cycle || !os.IsExist(err)) {
		return err
	}
	store, err := recovery.Open(journal)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, store.Close()) }()
	key := recovery.Key{Project: service.Project, Volume: 1}
	var stopped recovery.Record
	if fresh {
		stopped, err = store.Create(key)
	} else {
		stopped, err = store.Load(key)
	}
	if err != nil {
		return err
	}
	if cycle {
		disk.repeat = request.repeat
		if err := disk.create(ctx, bundle, journal); err != nil {
			return err
		}
	}
	owner := probeOwner{
		autoIdle: cycle && request.autoIdle,
		bundle:   bundle, kernel: kernel, store: store, port: port, disk: disk, out: out,
		current: func() error { return p.current(root, base) },
	}
	if cycle && request.checkpoint != nil && request.checkpoint.generation != 0 {
		owner.checkpoint = request.checkpoint
		owner.checkpoint.manifest = p.manifestHash
	}
	if cycle && request.recoverable {
		owner.receiptManifest = p.manifestHash
	}
	reads := owner.requests()
	reads.initial = initial
	reads.rehearse = cycle && request.rehearse
	g, start, err := wake.PrepareStart(store, stopped, port, 12*time.Second, reads.serve)
	if err != nil {
		return err
	}
	err = owner.run(ctx, g, start, reads)
	// A launcher can exit between the last reply and Kill. Reconcile
	// that exact Ready record even if Kill reports an error.
	if reads.rehearse {
		return owner.replace(ctx, start, reads.tokens[0], err)
	}
	if err != nil || !cycle {
		if cycle {
			// Even after saving sleep the first boot can fail to shut
			// down cleanly. Withdraw its offer before releasing the store.
			return errors.Join(err, g.Stop())
		}
		return err
	}
	if initial == "" {
		initial = reads.tokens[0]
	}
	if request.readURL {
		// Only the original owner knows this path. A recovery invocation
		// creates its own single-use URL even when it reclaims the same port.
		owner.readPath = newTrialToken()
	}
	return owner.resume(ctx, start, initial)
}

type probeOwner struct {
	readPath        string
	session         bool
	receiptManifest string
	checkpoint      *trialCheckpoint
	autoIdle        bool
	bundle, kernel  string
	store           *recovery.Store
	port            *forward.Port
	disk            *cycleDisk
	lost            *wake.Process
	out             io.Writer
	current         func() error
}

func (o *probeOwner) requests() *probeReads {
	r := &probeReads{
		current: o.current, addr: o.port.Address(), readPath: o.readPath,
		write:   o.disk != nil && o.disk.phase == probe.CycleCreate,
		warm:    o.disk != nil && (o.disk.phase == probe.CycleWarm || o.disk.phase == probe.CycleContinue),
		results: make(chan error, 2),
		// A resumed read has no checkpoint of its own and closes at once.
		peerClose: o.checkpoint != nil,
	}
	r.session.Store(o.session)
	return r
}

const (
	demandLimit   = 12 * time.Second
	probeLifetime = 20*time.Second + demandLimit
)

func (o *probeOwner) run(ctx context.Context, g *wake.Gate, start recovery.Record, reads *probeReads) (result error) {
	// Stop admission and persist intent before aborting the child. Giving
	// Launch the signal context can otherwise leave Ready on a manual stop.
	// Include the bounded wait for a wake request in the owner lifetime.
	lifetime, release := context.WithTimeout(context.Background(), probeLifetime)
	defer release()
	stopOnCancel := context.AfterFunc(ctx, func() { _ = g.Stop() })
	defer stopOnCancel()
	var dir string
	defer func() {
		if dir != "" {
			result = errors.Join(result, os.RemoveAll(dir))
		}
	}()
	var sleeping, killed bool
	var process *wake.Process
	var wire *powerConn
	defer func() {
		if killed {
			o.lost = process
			result = errors.Join(result, finishKilled(process))
			return
		}
		var stop error
		if !sleeping {
			stop = g.Stop()
		}
		if process == nil {
			result = errors.Join(result, stop, g.Drain(context.Background()))
			if wire != nil {
				result = errors.Join(result, wire.boot.Retire(context.Background()))
			}
			return
		}
		finish, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		shutdown := process.Finish(finish, wake.Graceful)
		exit := process.Wait()
		if finish.Err() != nil {
			join, done := context.WithTimeout(context.Background(), 3*time.Second)
			defer done()
			shutdown = errors.Join(shutdown, process.Finish(join, wake.Graceful))
		}
		result = errors.Join(result, stop, shutdown, exit)
	}()
	if reads.demand != nil {
		if err := reads.publish(o.out); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-g.Done():
			return context.Canceled
		case <-time.After(demandLimit):
			return context.DeadlineExceeded
		case got := <-reads.demand:
			if got != start {
				return recovery.ErrStale
			}
		}
	}
	if err := o.current(); err != nil {
		return err
	}
	var err error
	dir, err = os.MkdirTemp("/private/tmp", "sf-guest-")
	if err != nil {
		return err
	}
	// The first handler selected the mode before sending the demand.
	o.session = reads.session.Load()
	b := trialBoot{dir: dir, disk: o.disk, session: reads.warm && o.session}
	defer func() {
		clear(b.files[:])
		clear(b.service[:])
		clear(b.control[:])
	}()
	if err := b.pack(ctx, o.bundle, o.kernel, start); err != nil {
		return err
	}
	wire, peer, err := b.socket(g)
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(dir, "launcher"))
	// Let the owner handle terminal interrupts before the launcher exits.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if o.disk != nil {
		cmd.Args = append(cmd.Args, "volume", o.disk.phase)
	}
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir}
	cmd.ExtraFiles = []*os.File{peer}
	// The launcher exits after 15 seconds. Leave three seconds for
	// shutdown and a second of margin even if startup was slow.
	readsCtx, stopReads := context.WithTimeout(ctx, 11*time.Second)
	defer stopReads()
	process, err = g.Launch(lifetime, start, wire.boot, cmd)
	peer.Close()
	if err != nil {
		return err
	}
	if err := b.connect(ctx, wire, o.store, start, g, process); err != nil {
		return err
	}
	if err := o.current(); err != nil {
		return err
	}
	if err := readsCtx.Err(); err != nil {
		return err
	}
	if reads.demand == nil {
		if err := reads.publish(o.out); err != nil {
			return err
		}
	}
	idle, err := reads.receive(readsCtx, g, o.out, o.autoIdle)
	if err != nil {
		return err
	}
	if !reads.write && (!reads.warm || reads.terminal()) {
		return nil
	}
	if reads.rehearse {
		// Only after both HTTP replies, and only this invocation's child.
		if err := readsCtx.Err(); err != nil {
			return err
		}
		if err := cmd.Process.Kill(); err != nil {
			return err
		}
		killed = true
		return nil
	}
	// The last admitted callback has returned. The gate also checks its
	// own clock and refuses sleep if any work is still in flight.
	if !idle {
		if err := waitQuiet(readsCtx, g.Done(), time.Now().Add(trialQuiet)); err != nil {
			return err
		}
	}
	if err := readsCtx.Err(); err != nil {
		return err
	}
	sleeping, err = g.SleepIfIdle(trialQuiet)
	if err == nil && !sleeping {
		return recovery.ErrInvalid
	}
	return err
}
