package relay

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestProjects(t *testing.T) {
	a, b := net.Pipe()
	k := NewKey()
	peer := Route{Project: [32]byte{2}, Generation: 3, Service: 1}
	for _, bad := range []Route{
		{}, route, {Project: route.Project, Generation: 2, Service: 2},
		{Project: peer.Project, Service: 1}, {Project: peer.Project, Generation: 3},
	} {
		if _, err := OpenProjects(a, Host, route, bad, k); err != ErrProtocol {
			t.Fatal("invalid project pair", err)
		}
	}
	h, err := OpenProjects(a, Host, route, peer, k)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	g, err := OpenProjects(b, Guest, route, peer, k)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	echo := func(_ context.Context, data []byte) ([]byte, error) { return data, nil }
	for _, bad := range []Route{
		{}, {Project: route.Project, Generation: 3, Service: 1},
		{Project: peer.Project, Generation: 3, Service: 2},
		{Project: [32]byte{3}, Generation: 3, Service: 1},
	} {
		if _, err := h.Call(ctx, bad, []byte{1}); err != ErrProtocol {
			t.Fatal("invalid host route", err)
		}
		if err := g.Respond(ctx, bad, echo); err != ErrProtocol {
			t.Fatal("invalid guest route", err)
		}
	}
	done := make(chan error, 2)
	for _, r := range []Route{route, peer} {
		go func() {
			done <- g.Respond(ctx, r, func(_ context.Context, data []byte) ([]byte, error) {
				return append(data, r.Project[0]), nil
			})
		}()
	}
	for _, r := range []Route{peer, route} {
		reply, err := h.Call(ctx, r, []byte{9})
		if err != nil || len(reply) != 2 || reply[0] != 9 || reply[1] != r.Project[0] {
			t.Fatal("wrong project", reply, err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if _, err := h.Call(ctx, r, []byte{9}); err != ErrProtocol {
			t.Fatal("slot reused", err)
		}
	}
}

func TestProjectBinding(t *testing.T) {
	peer := Route{Project: [32]byte{2}, Generation: 3, Service: 1}
	for _, other := range [][2]Route{
		{peer, route}, {route, {Project: peer.Project, Generation: 4, Service: 1}},
		{route, {Project: peer.Project, Generation: 3, Service: 2}},
		{route, {Project: [32]byte{3}, Generation: 3, Service: 1}},
		{route, {}}, // single-project peer
	} {
		for _, role := range []Role{Host, Guest} {
			for _, sendPair := range []bool{true, false} {
				checkMismatch(t, role, sendPair, [2]Route{route, peer}, other)
			}
		}
	}
}

func checkMismatch(t *testing.T, role Role, sendPair bool, routes, other [2]Route) {
	t.Helper()
	a, b := net.Pipe()
	k := NewKey()
	pair, err := OpenProjects(a, role, routes[0], routes[1], k)
	if err != nil {
		t.Fatal(err)
	}
	defer pair.Close()
	otherRole := Host
	if role == Host {
		otherRole = Guest
	}
	remote, err := open(b, otherRole, other[0], other[1], k)
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	send, read := pair.link, remote
	if !sendPair {
		send, read = read, send
	}
	if err := read.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := send.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if n, err := read.Read(make([]byte, 1)); n != 0 || err != ErrProtocol {
		t.Fatal("accepted different project table", role, sendPair, n, err)
	}
}
