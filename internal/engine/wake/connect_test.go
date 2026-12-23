//go:build darwin || linux

package wake

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
)

type testBoot struct {
	boot    *session.Boot
	route   relay.Route
	peer    net.Conn
	guest   *relay.Link
	series  bool
	key     control.Key
	service relay.Key
}

func newTestBoot(t *testing.T, r recovery.Record) *testBoot {
	t.Helper()
	route := relay.Route{Project: r.Project, Generation: r.Generation, Service: 1}
	wire, peer := net.Pipe()
	var host session.Host
	boot, err := host.Begin(wire, route)
	check(t, err)
	t.Cleanup(func() {
		peer.Close()
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		check(t, boot.Retire(ctx))
	})
	return &testBoot{boot: boot, route: route, peer: peer, key: control.NewKey(), service: relay.NewKey()}
}

func (b *testBoot) serve(t *testing.T, sample func() control.Status) <-chan error {
	t.Helper()
	open := relay.Open
	if b.series {
		open = relay.OpenSeries
	}
	link, err := open(b.peer, relay.Guest, b.route, b.service)
	check(t, err)
	b.guest = link
	done := make(chan error, 1)
	go func() { done <- control.Serve(t.Context(), link, b.key, sample) }()
	t.Cleanup(func() { link.Close() })
	return done
}

func healthy() control.Status {
	return control.Status{Running: 2, MemoryBytes: 512 << 20}
}

func TestConnect(t *testing.T) {
	for _, mode := range []string{"ready", "one job", "extra job", "empty", "over budget", "stop", "interrupt", "lost child", "lost wire", "retire", "cancel", "replaced", "wrong key", "wrong relay"} {
		t.Run(mode, func(t *testing.T) {
			g, s, r := armed(t)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			b := newTestBoot(t, r)
			// Model an already started launcher. TestLauncherLifetime exercises
			// the same path with a real foreground child.
			p := &Process{gate: g, boot: b.boot, route: b.route, starting: r, ctx: ctx}
			got, err := g.claim(ctx, p)
			check(t, err)
			if got != r || g.Ready(r) != recovery.ErrInvalid {
				t.Fatal("published without authentication")
			}

			entered, release := make(chan struct{}), make(chan struct{})
			samples := 0
			b.series = mode == "ready"
			server := b.serve(t, func() control.Status {
				samples++
				status := healthy()
				if samples == 2 {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
					}
					switch mode {
					case "one job":
						status.Running--
					case "extra job":
						status.Running++
					case "empty":
						status.MemoryBytes = 0
					case "over budget":
						status.MemoryBytes++
					}
				}
				return status
			})
			var served atomic.Int32
			waiters := make(chan error, 2)
			for i := range 2 {
				id := byte(i + 1)
				got, first, err := g.Join(ctx)
				if got != r || first || err != nil {
					t.Fatal(got, first, err)
				}
				go func() {
					waiters <- g.DispatchService(ctx, func(call context.Context, ready recovery.Record, link *relay.Link) error {
						served.Add(1)
						if mode != "ready" || ready.Phase != recovery.Ready {
							return errors.New("unexpected dispatch")
						}
						reply, err := link.Call(call, id, []byte{id})
						if err == nil && (len(reply) != 1 || reply[0] != id) {
							return errors.New("wrong response")
						}
						return err
					})
				}()
			}
			key, service := b.key, b.service
			if mode == "wrong key" {
				key = control.NewKey()
			}
			if mode == "wrong relay" {
				service = relay.NewKey()
			}
			var client *control.Client
			result := make(chan error, 1)
			go func() {
				var err error
				client, err = p.Connect(key, service, b.series)
				result <- err
			}()
			want := r
			want.Phase = recovery.Stopped
			if mode == "wrong key" || mode == "wrong relay" {
				want = r
			} else {
				select {
				case <-entered:
				case err := <-result:
					t.Fatal("missing status", err)
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if got, err := s.Load(r.Key); got != r || err != nil {
					t.Fatal("early publication", got, err)
				}
				if _, err := p.Connect(key, service, false); err != recovery.ErrStale {
					t.Fatal("second connection", err)
				}
				switch mode {
				case "ready":
					want.Phase = recovery.Ready
				case "stop":
					check(t, g.Stop())
				case "interrupt":
					g.Interrupt()
					want = r
				case "lost child":
					if !g.interruptIfActive(context.Canceled) {
						t.Fatal("missed exit")
					}
					want = r
				case "lost wire":
					check(t, b.peer.Close())
					want = r
				case "retire":
					check(t, b.boot.Retire(ctx))
					want = r
				case "cancel":
					cancel()
					want = r
				case "replaced":
					want, err = s.Recover(r.Key)
					check(t, err)
				}
				close(release)
			}
			err = <-result
			if (err == nil) != (mode == "ready") || (client != nil) != (err == nil) {
				t.Fatal("connection result", err)
			}
			if mode == "ready" {
				for id := byte(1); id <= 2; id++ {
					check(t, b.guest.Respond(ctx, id, func(_ context.Context, data []byte) ([]byte, error) { return data, nil }))
				}
			}
			switch mode {
			case "one job", "extra job", "empty", "over budget":
				if !errors.Is(err, ErrNotReady) {
					t.Fatal("wrong refusal", err)
				}
			}
			for range 2 {
				if err := <-waiters; (err == nil) != (mode == "ready") {
					t.Fatal("waiter", err)
				}
			}
			if mode != "ready" && served.Load() != 0 {
				t.Fatal("served failed launch")
			}
			if got, err := s.Load(r.Key); got != want || err != nil {
				t.Fatal("wrong intent", got, want, err)
			}
			if mode == "lost wire" && !errors.Is(g.launchFailure(), ErrStartupLost) {
				t.Fatal("lost startup intent", g.launchFailure())
			}
			if mode == "ready" {
				check(t, g.DispatchService(ctx, func(_ context.Context, got recovery.Record, link *relay.Link) error {
					if got != want || link != p.link {
						t.Fatal("wrong live service")
					}
					return nil
				}))
				if _, err := p.Connect(key, service, false); err != recovery.ErrStale {
					t.Fatal("reconnected", err)
				}
				check(t, client.Shutdown(ctx))
				check(t, <-server)
				check(t, g.Stop())
			}
			check(t, g.Drain(t.Context()))
		})
	}
}

func TestConnectPublication(t *testing.T) {
	g, s, r := armed(t)
	ctx := t.Context()
	if err := g.DispatchService(ctx, nil); err != recovery.ErrInvalid {
		t.Fatal(err)
	}
	reject := func(context.Context, recovery.Record, *relay.Link) error {
		t.Fatal("unexpected service dispatch")
		return nil
	}
	b := newTestBoot(t, r)
	p := &Process{gate: g, ctx: ctx, boot: b.boot, route: b.route, starting: r}
	_, err := g.claim(ctx, p)
	check(t, err)
	check(t, b.boot.Retire(ctx))
	// Enter the commit path directly to model a loss after the last
	// pre-commit check. Only recovery may use the saved record.
	if err := g.publish(r, p); err != session.ErrRetired {
		t.Fatal("published after retirement", err)
	}
	r.Phase = recovery.Ready
	if got, err := s.Load(r.Key); got != r || err != nil {
		t.Fatal(got, err)
	}
	if err := g.DispatchService(ctx, reject); err != session.ErrRetired {
		t.Fatal(err)
	}
	check(t, g.Drain(ctx))

	other, _, record := armed(t)
	_, err = other.Claim(ctx)
	check(t, err)
	check(t, other.Ready(record))
	if err := other.DispatchService(ctx, reject); err != recovery.ErrInvalid {
		t.Fatal("unowned dispatch", err)
	}
	check(t, other.Stop())
	check(t, other.Drain(ctx))
}
