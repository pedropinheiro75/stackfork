//go:build enginevm

package apple

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/delivery"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/grant"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
)

type damagedStream struct {
	net.Conn
	truncate bool
}

func (s damagedStream) Write(b []byte) (int, error) {
	if s.truncate {
		return s.Conn.Write(b[:len(b)-1])
	}
	b[len(b)-1] ^= 1
	return s.Conn.Write(b)
}

func TestFileDelivery(t *testing.T) {
	for _, kind := range []string{"ok", "other project", "other generation", "other job", "bad proof", "bad tag", "wrong key", "short request", "short response"} {
		t.Run(kind, func(t *testing.T) {
			host, guest := net.Pipe()
			defer host.Close()
			defer guest.Close()
			a := delivery.NewKeys()
			b := a
			scope := delivery.ControlScope()
			switch kind {
			case "other project":
				scope.Project[0]++
			case "other generation":
				scope.Generation++
			case "other job":
				scope.Job++
			case "bad proof", "short request":
				guest = damagedStream{guest, kind == "short request"}
			case "bad tag", "short response":
				host = damagedStream{host, kind == "short response"}
			case "wrong key":
				b[32] ^= 1
			}
			result := make(chan error, 1)
			go func() {
				err := a.Offer(host, delivery.ControlScope(), func() bool { return true })
				host.Close()
				result <- err
			}()
			calls := 0
			err := b.Request(guest, scope, func(value []byte) error {
				calls++
				if string(value) != delivery.Marker {
					t.Error("wrong marker")
				}
				return nil
			})
			guest.Close()
			sent := <-result
			if a != (delivery.Keys{}) || b != (delivery.Keys{}) {
				t.Fatal("delivery keys retained")
			}
			var wantHost, wantGuest error
			wantCalls := 0
			switch kind {
			case "ok":
				wantCalls = 1
			case "bad proof", "other project", "other generation", "other job":
				wantHost, wantGuest = grant.ErrDenied, io.EOF
			case "short request":
				wantHost, wantGuest = io.ErrUnexpectedEOF, io.ErrShortWrite
			case "short response":
				wantHost, wantGuest = io.ErrShortWrite, io.ErrUnexpectedEOF
			default:
				wantGuest = grant.ErrDenied
			}
			if calls != wantCalls || !errors.Is(sent, wantHost) || !errors.Is(err, wantGuest) {
				t.Fatalf("installs %d, offer %v, request %v", calls, sent, err)
			}
		})
	}
}

// Exercise the authorization point after the host reads the full request.
func TestWakeFileAdmission(t *testing.T) {
	for _, kind := range []string{"starting", "stop", "cancel", "superseded", "closed", "suspend", "wrong project", "wrong generation", "unreserved generation", "wrong service", "wrong volume", "missing gate", "ready"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			g := &readiness{route: forward.Route{Service: forward.Service{Project: [32]byte{1}, Slot: 1}}}
			dir, r, peer := newJournal(t, g.route.Project)
			g.prepareLaunch(t, dir, r, peer)
			l := g.launch
			got, first, err := l.gate.Join(ctx)
			if err != nil || !first || got != l.expected {
				t.Fatal("reservation", got, first, err)
			}
			host, guest := net.Pipe()
			defer host.Close()
			defer guest.Close()
			a := delivery.NewKeys()
			b := a
			scope := g.fileScope()
			if scope.Project != r.Project || scope.Generation != got.Generation || scope.Job != 1 {
				t.Fatal("wrong file scope")
			}
			if kind == "unreserved generation" {
				// Both sides agree on the proof. Only the journal can
				// show that this generation was never reserved.
				g.route.Generation++
				scope = g.fileScope()
			}
			g.host = &session.Host{}
			bound, err := g.openSession(host, g.powerSample)
			if err != nil {
				t.Fatal(err)
			}
			defer bound.retire(t)
			done := make(chan error, 1)
			var called bool
			go func() {
				done <- b.Request(guest, scope, func([]byte) error { called = true; return nil })
				guest.Close()
			}()
			checked := false
			var changeErr error
			offered := a.Offer(bound, scope, func() bool {
				checked = true
				switch kind {
				case "suspend":
					g.changed.Store(true)
				case "stop":
					changeErr = l.gate.Stop()
				case "cancel":
					cancel()
				case "superseded":
					_, changeErr = l.store.Recover(got.Key)
				case "closed":
					changeErr = l.store.Close()
				case "wrong project":
					g.route.Project[0]++
				case "wrong generation":
					g.route.Generation++
				case "wrong service":
					g.route.Slot++
				case "wrong volume":
					l.expected.Volume++
				case "missing gate":
					g.launch = nil
				case "ready":
					changeErr = l.gate.Ready(got)
				}
				return g.authorizeFile(ctx, scope)
			})
			bound.Close()
			received := <-done
			if changeErr != nil || !checked || a != (delivery.Keys{}) || b != (delivery.Keys{}) {
				t.Fatal("setup or cleanup", changeErr)
			}
			if kind == "starting" {
				if offered != nil || received != nil || !called {
					t.Fatal(offered, received, called)
				}
			} else if offered != grant.ErrDenied || received != io.EOF || called {
				t.Fatal("unexpected delivery", offered, received, called)
			}
			if kind == "suspend" {
				g.resume(t, ctx)
				if saved, err := l.store.Load(got.Key); err != nil || saved != got {
					t.Fatal("suspend changed intent", saved, err)
				}
				if err := l.gate.Ready(got); err != context.Canceled {
					t.Fatal("stale readiness", err)
				}
			}
			if kind == "superseded" || kind == "closed" {
				if err := l.gate.Stop(); err == nil {
					t.Fatal("retirement unexpectedly saved")
				}
			}
		})
	}
}

// The relay boots reserve the sample for the primary service only.
// Control-only boots have no route and keep their fixed fixture identity.
func (g *readiness) fileScope() grant.Scope {
	scope := delivery.ControlScope()
	if g != nil {
		scope.Project = g.route.Project
		scope.Generation = g.route.Generation
	}
	return scope
}

// No packet fields select a project. Recheck the host's reservation
// after the proof arrives. A later stop still requires guest teardown.
func (g *readiness) authorizeFile(ctx context.Context, scope grant.Scope) bool {
	if ctx.Err() != nil || scope != g.fileScope() {
		return false
	}
	if g == nil {
		return true
	}
	wire := g.connection.Load()
	if wire == nil || !wire.check() || !wire.boot.Allows(relayRoute(g.route)) {
		return false
	}
	if g.route.Project != ([32]byte{1}) || g.route.Slot != 1 || g.route.Generation == 0 {
		return false
	}
	if g.launch == nil {
		return !journalMode(g.mode)
	}
	l := g.launch
	want := l.expected
	if want.Phase != recovery.Starting || want.Project != g.route.Project || want.Generation != g.route.Generation || want.Volume != 1 {
		return false
	}
	saved, err := l.store.Load(want.Key)
	if err != nil || saved != want || ctx.Err() != nil {
		return false
	}
	select {
	case <-l.gate.Done():
		return false
	default:
		return true
	}
}

// Keep the offer in the drain set, including the wait for the proof.
func (g *readiness) offerFile(ctx context.Context, conn net.Conn, keys *delivery.Keys) error {
	defer clear(keys[:])
	scope := g.fileScope()
	offer := func(ctx context.Context) error {
		return keys.Offer(conn, scope, func() bool { return g.authorizeFile(ctx, scope) })
	}
	if g == nil {
		return offer(ctx)
	}
	return g.connection.Load().boot.Run(ctx, relayRoute(g.route), offer)
}

// Delay the return from Read after the transport has unblocked it.
// Retirement must still wait for the offer to finish clearing its keys.
type heldProof struct {
	net.Conn
	started, unblocked, release chan struct{}
}

func (p heldProof) Read(b []byte) (int, error) {
	close(p.started)
	n, err := p.Conn.Read(b)
	close(p.unblocked)
	<-p.release
	return n, err
}

func TestSuspendDuringProof(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &readiness{host: &session.Host{}, route: forward.Route{Service: forward.Service{Project: [32]byte{1}, Slot: 1}}}
		dir, r, peer := newJournal(t, g.route.Project)
		g.prepareLaunch(t, dir, r, peer)
		l := g.launch
		saved, first, err := l.gate.Join(t.Context())
		if err != nil || !first || saved != l.expected {
			t.Fatal("reservation", err)
		}
		host, guest := net.Pipe()
		defer guest.Close()
		p := heldProof{host, make(chan struct{}), make(chan struct{}), make(chan struct{})}
		defer close(p.release)
		bound, err := g.openSession(p, g.powerSample)
		if err != nil {
			t.Fatal(err)
		}
		keys := delivery.NewKeys()
		done := make(chan error, 1)
		go func() { done <- g.offerFile(t.Context(), bound, &keys) }()
		<-p.started
		synctest.Wait()
		g.changed.Store(true)
		if bound.check() {
			t.Fatal("offer survived suspend")
		}
		select {
		case <-p.unblocked:
		case <-time.After(time.Second):
			t.Fatal("proof read still blocked")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := bound.boot.Retire(ctx); err != context.DeadlineExceeded {
			t.Fatal("retired before offer drained", err)
		}
		p.release <- struct{}{}
		if err := <-done; err != session.ErrRetired || keys != (delivery.Keys{}) {
			t.Fatal("offer survived or kept keys", err)
		}
		g.resume(t, t.Context())
		if got, err := l.store.Load(saved.Key); err != nil || got != saved {
			t.Fatal("changed launch", got, err)
		}
		if err := l.gate.Ready(saved); err != context.Canceled {
			t.Fatal("stale readiness", err)
		}
	})
}
