//go:build enginevm && enginecli

package apple

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

func checkPairWake(t *testing.T, ctx context.Context, target int, client *control.Client, link *relay.Projects, store *recovery.Store, pair *[2]preparedInput, ports [2]*forward.Port, reads *[2]pairedRead, idle [2]*pairedIdle, request func(string, *pairedRead) func(int)) {
	t.Helper()
	old, peer := &reads[target], &reads[1-target]
	port := ports[target]
	get := func(r *pairedRead, want int) {
		t.Helper()
		request(r.host, r)(want)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	saved := func(want recovery.Record) {
		t.Helper()
		if got, err := store.Load(want.Key); err != nil || got != want {
			t.Fatal("wrong paired launch", got, err)
		}
	}
	retire := func(r *pairedRead, action string) {
		t.Helper()
		must(port.Retire(ctx, r.route()))
		send := func(ctx context.Context, action string) error {
			reply, err := link.Call(ctx, relayRoute(r.route()), []byte(action))
			if err != nil {
				return err
			}
			if string(reply) != action {
				return relay.ErrProtocol
			}
			return nil
		}
		must(<-sampleRetirement(t, ctx, client, action, send))
	}
	next := &pairedRead{record: old.record, host: old.host, digest: old.digest}
	next.record.Generation++
	var token [16]byte
	rand.Read(token[:])
	next.token = hex.EncodeToString(token[:])
	request(peer.host, next)(502)
	if peer.used.Load() {
		t.Fatal("crossed request consumed the peer read")
	}
	first, other := request(old.host, old), request(peer.host, peer)
	for _, p := range idle {
		select {
		case <-p.entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	app, survivor := idle[target], idle[1-target]
	time.Sleep(pairedQuiet)
	app.tick(t, false)
	survivor.tick(t, false)
	close(app.release)
	first(200)
	app.observe(t, ctx, client)
	app.tick(t, true)
	survivor.tick(t, false)
	asleep := old.record
	asleep.Phase = recovery.Sleeping
	saved(asleep)
	saved(peer.record)
	retire(old, "sleep")
	survivor.tick(t, false)
	close(survivor.release)
	other(200)
	saved(peer.record)
	t.Log("idle sleep", old.host, "with an active GET on", peer.host)
	gate, err := wake.Open(store, asleep.Key, 3*time.Second)
	must(err)
	defer gate.Interrupt()
	// Only the new, exact GET may claim a reservation or send the wake.
	next.resume = func(ctx context.Context) (err error) {
		defer func() {
			if err != nil {
				t.Errorf("could not wake %s: %v", next.host, err)
			}
		}()
		starting, first, err := gate.Join(ctx)
		if err != nil {
			return err
		}
		expected := next.record
		expected.Phase = recovery.Starting
		if !first || starting != expected {
			return recovery.ErrStale
		}
		reply, err := link.Call(ctx, relayRoute(next.route()), []byte("wake"))
		if err != nil {
			return err
		}
		if string(reply) != "wake" {
			return relay.ErrProtocol
		}
		status, err := client.Status(ctx)
		if err != nil {
			return err
		}
		if status.Running != 2 || status.MemoryBytes == 0 {
			return relay.ErrProtocol
		}
		return gate.Ready(starting)
	}
	dispatch := func(ctx context.Context, route relay.Route, p []byte) (body []byte, err error) {
		err = gate.Dispatch(ctx, func(ctx context.Context, r recovery.Record) error {
			if r != next.record || route != relayRoute(next.route()) {
				return recovery.ErrStale
			}
			reply, e := link.Call(ctx, route, p)
			body = reply
			return e
		})
		return
	}
	must(port.Activate(next.route(), next.handler(store, dispatch)))
	get(old, 502)
	request(peer.host, next)(502)
	saved(peer.record)
	saved(asleep)
	if next.used.Load() {
		t.Fatal("old URL started the replacement")
	}
	if _, err := link.Call(ctx, relayRoute(old.route()), []byte("wake")); err != relay.ErrProtocol {
		t.Fatal("accepted stale wake route", err)
	}
	get(next, 200)
	if _, err := dispatch(ctx, relayRoute(peer.route()), []byte(next.token)); err != recovery.ErrStale {
		t.Fatal("accepted peer route on replacement", err)
	}
	saved(next.record)
	saved(peer.record)
	if _, err := store.Update(asleep, recovery.Stopped); err != recovery.ErrStale {
		t.Fatal("accepted stale stop", err)
	}
	get(next, 502)
	must(gate.Stop())
	stopped := next.record
	stopped.Phase = recovery.Stopped
	saved(stopped)
	retire(next, "stop")
	get(next, 502)
	if _, err := wake.Open(store, stopped.Key, time.Second); err != recovery.ErrNotSleeping {
		t.Fatal("manual stop allowed wake", err)
	}
	pair[target].launch = stopped
	saved(peer.record)
	pair[1-target].launch = survivor.stop(t, store)
	saved(pair[1-target].launch)
	must(ports[1-target].Retire(ctx, peer.route()))
	t.Log("woke and stopped", next.host, "generation", next.record.Generation, "with live peer", peer.host)
}
