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

	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

type probeReads struct {
	addr      string
	tokens    [2]string
	published atomic.Bool
	used      [2]atomic.Bool
	results   chan error
}

func (r *probeReads) serve(ctx context.Context, g *wake.Gate, route forward.Route, c net.Conn) {
	if !r.published.Load() || c.SetDeadline(time.Now().Add(3*time.Second)) != nil {
		return
	}
	req, err := http.ReadRequest(bufio.NewReader(io.LimitReader(c, 4096)))
	if err != nil {
		return
	}
	defer req.Body.Close()
	if req.Method == http.MethodGet && req.Body == http.NoBody && req.Host == r.addr {
		for i, token := range r.tokens {
			if req.RequestURI != "/"+token || !r.used[i].CompareAndSwap(false, true) {
				continue
			}
			r.results <- g.DispatchService(ctx, func(call context.Context, ready recovery.Record, link *relay.Link) error {
				if ready.Project != route.Project || ready.Generation != route.Generation || ready.Volume != 1 || route.Slot != 1 {
					return forward.ErrRoute
				}
				body, err := link.Call(call, byte(i+1), []byte(token))
				if err != nil || string(body) != "api:"+token {
					return relay.ErrProtocol
				}
				_, err = fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
				return err
			})
			return
		}
	}
	io.WriteString(c, "HTTP/1.1 404 Not Found\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
}

func (r *probeReads) receive(ctx context.Context, g *wake.Gate, out io.Writer) error {
	for i := range r.tokens {
		var token [16]byte
		rand.Read(token[:])
		r.tokens[i] = hex.EncodeToString(token[:])
	}
	r.published.Store(true)
	for _, token := range r.tokens {
		if _, err := fmt.Fprintf(out, "http://%s/%s\n", r.addr, token); err != nil {
			return err
		}
	}
	window, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for range r.tokens {
		select {
		case <-window.Done():
			return window.Err()
		case <-g.Done():
			return context.Canceled
		case err := <-r.results:
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// ProbePrepared runs the fixed diskless API once on the prepared port.
// Its two URLs are valid only for this invocation. The journal belongs to
// this disposable preparation, separate from Docker intent and storage.
func ProbePrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := readPrepared(root, base)
	if err != nil {
		return err
	}
	if err := CheckBundle(bundle, kernel); err != nil {
		return err
	}
	if err := p.current(root, base); err != nil {
		return err
	}
	service := forward.Service{Project: [32]byte{1}, Slot: 1}
	port, err := forward.Reserve(service, p.manifest.Ports[0].Host)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, port.Close(context.Background())) }()
	if err := p.current(root, base); err != nil {
		return err
	}

	// The pinned init has one local service and volume. Scope that fixed
	// identity to the checked project. Never recreate a missing record.
	journal := filepath.Join(base, p.manifest.Project, "guest-probe")
	err = os.Mkdir(journal, 0700)
	fresh := err == nil
	if !fresh && !os.IsExist(err) {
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
	dir, err := os.MkdirTemp("/private/tmp", "sf-guest-")
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(dir)) }()
	reads := probeReads{addr: port.Address(), results: make(chan error, 2)}
	g, start, err := wake.PrepareStart(store, stopped, port, 12*time.Second, reads.serve)
	if err != nil {
		return err
	}
	// Stop admission and persist intent before aborting the child. Giving
	// Launch the signal context can otherwise leave Ready on a manual stop.
	lifetime, release := context.WithTimeout(context.Background(), 20*time.Second)
	defer release()
	stopOnCancel := context.AfterFunc(ctx, func() { _ = g.Stop() })
	defer stopOnCancel()
	var process *wake.Process
	var wire *powerConn
	defer func() {
		stop := g.Stop()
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
	b := trialBoot{dir: dir}
	defer func() {
		clear(b.files[:])
		clear(b.service[:])
		clear(b.control[:])
	}()
	if err := b.pack(ctx, bundle, kernel, start); err != nil {
		return err
	}
	wire, peer, err := b.socket(g)
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(dir, "launcher"))
	// Let the owner handle terminal interrupts before the launcher exits.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
	if err := b.connect(ctx, wire, store, start, g, process); err != nil {
		return err
	}
	if err := p.current(root, base); err != nil {
		return err
	}
	if err := readsCtx.Err(); err != nil {
		return err
	}
	return reads.receive(readsCtx, g, out)
}
