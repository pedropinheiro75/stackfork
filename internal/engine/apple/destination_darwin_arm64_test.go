//go:build enginevm

package apple

import (
	"net/netip"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/grant"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

func TestServiceDestination(t *testing.T) {
	p := probe.Launch{
		Version: 1, Mode: probe.TwoProjects,
		Primary: relay.Route{Project: [32]byte{1}, Generation: 4, Service: 1},
		Peer:    relay.Route{Project: [32]byte{2}, Generation: 11, Service: 1},
		File:    grant.Scope{Project: [32]byte{1}, Generation: 4, Job: 1},
		Budget:  guest.Budget{CPU: 500, Memory: 64 << 20, Tasks: 32},
	}
	a := netip.MustParseAddrPort("10.1.0.2:18080")
	b := netip.MustParseAddrPort("10.2.0.2:18080")
	for _, tc := range []struct {
		route, other    relay.Route
		target, foreign netip.AddrPort
	}{{p.Primary, p.Peer, b, a}, {p.Peer, p.Primary, a, b}} {
		d, err := p.Destination(tc.route)
		if err != nil || !d.Allows(tc.route, "api", "tcp4", tc.target) {
			t.Fatal("expected local API", err)
		}
		stale, wrong := tc.route, tc.route
		stale.Generation--
		wrong.Service++
		for _, r := range []relay.Route{tc.other, stale, wrong, {}} {
			if d.Allows(r, "api", "tcp4", tc.target) {
				t.Fatal("accepted another route", r)
			}
		}
		for _, target := range []netip.AddrPort{
			tc.foreign, netip.AddrPortFrom(tc.target.Addr(), 18081),
			netip.AddrPortFrom(netip.AddrFrom16(tc.target.Addr().As16()), 18080),
			netip.MustParseAddrPort("127.0.0.1:18080"),
			netip.MustParseAddrPort("192.0.2.1:18080"), {},
		} {
			if d.Allows(tc.route, "api", "tcp4", target) {
				t.Fatal("accepted another endpoint", target)
			}
		}
		if d.Allows(tc.route, "db", "tcp4", tc.target) || d.Allows(tc.route, "api", "udp4", tc.target) {
			t.Fatal("accepted another name or transport")
		}
		if _, err := p.Destination(stale); err == nil {
			t.Fatal("bound a stale route")
		}
	}
	next := p.Primary
	next.Generation++
	if _, err := p.Destination(next); err == nil {
		t.Fatal("authorized a replacement on a fixed launch")
	}
	p.Mode = probe.SharedWake
	p.Peer.Generation = p.Primary.Generation - 1
	d, err := p.Destination(next)
	if err != nil || !d.Allows(next, "api", "tcp4", b) || d.Allows(p.Primary, "api", "tcp4", b) {
		t.Fatal("invalid replacement destination", err)
	}
	next.Generation++
	if _, err := p.Destination(next); err == nil {
		t.Fatal("authorized another replacement")
	}
	if _, err := p.RetryDestination(probe.RetryPhase, next); err == nil {
		t.Fatal("accepted retry on the wrong initial generation")
	}
	retry := p
	retry.Primary.Generation, retry.Peer.Generation, retry.File.Generation = 3, 2, 3
	for _, bad := range []relay.Route{retry.Primary, retry.Peer, p.Primary, next} {
		if _, err := retry.RetryDestination(probe.RetryPhase, bad); err == nil {
			t.Fatal("accepted wrong retry route")
		}
	}
	next.Generation = 5
	for _, phase := range []string{"", "checkout-shared", "checkout-fail"} {
		if _, err := retry.RetryDestination(phase, next); err == nil {
			t.Fatal("accepted retry outside the retry phase", phase)
		}
	}
	if d, err := retry.RetryDestination(probe.RetryPhase, next); err != nil || !d.Allows(next, "api", "tcp4", b) || d.Allows(next, "api", "tcp4", a) {
		t.Fatal("wrong retry destination", err)
	}
	absent := p.Peer
	p.Mode, p.Peer = probe.Normal, relay.Route{}
	if _, err := p.Destination(absent); err == nil {
		t.Fatal("bound an absent peer")
	}
	if _, err := p.Destination(p.Peer); err == nil || (probe.Destination{}).Allows(p.Peer, "api", "tcp4", netip.AddrPort{}) {
		t.Fatal("accepted an empty grant")
	}
	if _, err := p.Destination(p.Primary); err != nil {
		t.Fatal(err)
	}
	p.Primary.Generation++
	if _, err := p.Destination(p.Primary); err == nil {
		t.Fatal("bound an invalid launch")
	}
}
