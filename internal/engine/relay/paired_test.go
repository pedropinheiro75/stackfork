package relay

import (
	"context"
	"encoding/binary"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

var partner = Route{Project: [32]byte{2}, Generation: 7, Service: 1}

type openPair func(Wire, Role, Route, Route, Key) (*Projects, error)

// openBoth connects a host and a guest that each choose their own profile and
// routes.
func openBoth(t *testing.T, host, guest openPair, routes, other [2]Route) (*Projects, *Projects) {
	t.Helper()
	a, b := net.Pipe()
	k := NewKey()
	h, err := host(a, Host, routes[0], routes[1], k)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	g, err := guest(b, Guest, other[0], other[1], k)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	return h, g
}

func projectReads(t *testing.T) (*Projects, *Projects) {
	t.Helper()
	routes := [2]Route{route, partner}
	return openBoth(t, OpenProjectReads, OpenProjectReads, routes, routes)
}

func echoReads(_ context.Context, p []byte) ([]byte, error) { return p, nil }

func readTurn(t *testing.T, h, g *Projects, r Route) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- g.Respond(ctx, r, func(_ context.Context, p []byte) ([]byte, error) { return append(p, r.Project[0]), nil })
	}()
	got, err := h.Call(ctx, r, []byte("x"))
	if err != nil || string(got) != string([]byte{'x', r.Project[0]}) {
		t.Fatal("wrong reply", r.Project[0], got, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func refuseTurn(t *testing.T, h, g *Projects, r Route) {
	t.Helper()
	if _, err := h.Call(t.Context(), r, []byte("x")); err != ErrProtocol {
		t.Fatal("unexpected call", r.Project[0], r.Generation, err)
	}
	if err := g.Respond(t.Context(), r, echoReads); err != ErrProtocol {
		t.Fatal("unexpected response", r.Project[0], r.Generation, err)
	}
}

// Each project has exactly its own calls at one generation, in any order.
func TestProjectReads(t *testing.T) {
	for name, order := range map[string][]Route{
		"in_turn":      {route, partner, route, partner, route, partner, route, partner},
		"first_first":  {route, route, route, route, partner, partner, partner, partner},
		"second_first": {partner, partner, partner, partner, route, route, route, route},
	} {
		t.Run(name, func(t *testing.T) {
			h, g := projectReads(t)
			used := map[Route]int{}
			for _, r := range order {
				for _, own := range []Route{route, partner} {
					// The next generation is the successor in the wake profiles.
					next, earlier, service := own, own, own
					next.Generation++
					earlier.Generation--
					service.Service++
					for _, bad := range []Route{next, earlier, service, {}} {
						refuseTurn(t, h, g, bad)
					}
				}
				readTurn(t, h, g, r)
				if used[r]++; used[r] == ProjectReads {
					refuseTurn(t, h, g, r)
				}
			}
			if used[route] != ProjectReads || used[partner] != ProjectReads {
				t.Fatal("wrong number of calls", used[route], used[partner])
			}
		})
	}
}

// Neither series accepts another kind of call or an early end.
func TestProjectReadsProfile(t *testing.T) {
	h, g := projectReads(t)
	for _, r := range []Route{route, partner} {
		if err := h.Exchange(t.Context(), r, []byte("x"), func(context.Context, *Stream) error { return nil }); err != ErrProtocol {
			t.Fatal("accepted a stream", err)
		}
		if err := g.ServeExchange(t.Context(), r, func(context.Context, []byte, *Stream) error { return nil }); err != ErrProtocol {
			t.Fatal("served a stream", err)
		}
		readTurn(t, h, g, r)
		if err := h.RetireSeries(t.Context(), r); err != ErrProtocol {
			t.Fatal("retired a fixed series", err)
		}
		readTurn(t, h, g, r)
	}
	// No successor exists, so the last generation is as good as any other.
	last := partner
	last.Generation = ^uint64(0)
	h, g = openBoth(t, OpenProjectReads, OpenProjectReads, [2]Route{route, last}, [2]Route{route, last})
	readTurn(t, h, g, last)
	refuseTurn(t, h, g, Route{Project: last.Project, Service: 1})

	a, _ := net.Pipe()
	for _, bad := range []Route{{}, route, {Project: route.Project, Generation: 9, Service: 1}} {
		if _, err := OpenProjectReads(a, Host, route, bad, NewKey()); err != ErrProtocol {
			t.Fatal("accepted an invalid pair", err)
		}
	}
}

// Both ends need this profile and the same routes in the same order.
func TestProjectReadsMismatch(t *testing.T) {
	routes := [2]Route{route, partner}
	later := partner
	later.Generation++
	refuse := func(name string, host, guest openPair, own, other [2]Route) {
		t.Helper()
		for _, fromHost := range []bool{true, false} {
			h, g := openBoth(t, host, guest, own, other)
			send, read := h, g
			if !fromHost {
				send, read = g, h
			}
			if err := read.SetDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := send.Write([]byte{1}); err != nil {
				t.Fatal(err)
			}
			if n, err := read.Read(make([]byte, 1)); n != 0 || err != ErrProtocol {
				t.Fatal("accepted another profile", name, fromHost, n, err)
			}
		}
	}
	for name, open := range map[string]openPair{
		"single": OpenProjects, "series": OpenProjectSeries, "cycle": OpenProjectCycle, "retry": OpenProjectRetry,
	} {
		refuse(name, OpenProjectReads, open, routes, routes)
		refuse(name, open, OpenProjectReads, routes, routes)
	}
	refuse("order", OpenProjectReads, OpenProjectReads, routes, [2]Route{partner, route})
	refuse("generation", OpenProjectReads, OpenProjectReads, routes, [2]Route{route, later})
}

// The bindings are spelled out, so that a change to an older profile shows.
func TestProjectBindings(t *testing.T) {
	want := func(suffix string) string {
		b := append([]byte("stackfork/relay/v1"), byte(Host))
		for _, r := range []Route{route, partner} {
			b = append(b, r.Project[:]...)
			b = binary.BigEndian.AppendUint64(b, r.Generation)
			b = binary.BigEndian.AppendUint16(b, r.Service)
		}
		return string(binary.BigEndian.AppendUint64(append(b, suffix...), 9))
	}
	for suffix, open := range map[string]openPair{
		"": OpenProjects, "series": OpenProjectSeries, "series/cycle-v1": OpenProjectCycle,
		"series/cycle-v1/retry": OpenProjectRetry, "series/fixed-v1": OpenProjectReads,
	} {
		a, b := net.Pipe()
		p, err := open(a, Host, route, partner, NewKey())
		if err != nil {
			t.Fatal(err)
		}
		if got := string(p.link.binding(Host, 9)); got != want(suffix) {
			t.Errorf("binding of %q changed", suffix)
		}
		p.Close()
		b.Close()
	}
}

// A cancelled call uses up only the series of its own project.
func TestProjectReadsCancellation(t *testing.T) {
	for i, dropped := range []Route{route, partner} {
		synctest.Test(t, func(t *testing.T) {
			live := [2]Route{partner, route}[i]
			h, g := projectReads(t)
			readTurn(t, h, g, dropped)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				done <- g.Respond(t.Context(), dropped, func(call context.Context, _ []byte) ([]byte, error) {
					cancel()
					<-call.Done()
					return nil, call.Err()
				})
			}()
			if _, err := h.Call(ctx, dropped, []byte("x")); err != context.Canceled {
				t.Fatal("expected a cancellation", err)
			}
			if err := <-done; err != context.Canceled {
				t.Fatal("the guest missed the cancellation", err)
			}
			refuseTurn(t, h, g, dropped)
			for range ProjectReads {
				readTurn(t, h, g, live)
			}
			refuseTurn(t, h, g, live)
		})
	}
}

// An idle owner sees the end of the guest, and an idle guest the end of the host.
func TestProjectReadsLost(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h, g := projectReads(t)
		readTurn(t, h, g, route)
		waiting := make(chan error, 1)
		go func() { waiting <- g.Respond(t.Context(), partner, echoReads) }()
		synctest.Wait()
		select {
		case <-h.Done():
			t.Fatal("the link ended by itself")
		default:
		}
		h.Close()
		<-h.Done()
		<-g.Done()
		if err := <-waiting; err == nil {
			t.Fatal("the guest answered without a request")
		}
		if _, err := h.Call(t.Context(), partner, []byte("x")); err == nil {
			t.Fatal("called a lost guest")
		}
	})
}

// Only the next turn of a series may arrive, and never one past its limit.
func TestProjectReadsFrames(t *testing.T) {
	for _, r := range []Route{route, partner} {
		for _, ordinal := range []byte{0, 2, ProjectReads + 1} {
			h, g := projectReads(t)
			if ordinal > ProjectReads {
				for range ProjectReads {
					readTurn(t, h, g, r)
				}
			}
			if err := h.link.send(t.Context(), seriesID(h.slot(r)), []byte{ordinal, 1}); err != nil {
				t.Fatal(err)
			}
			if _, err := g.Read(make([]byte, 1)); err != ErrProtocol {
				t.Fatal("accepted a wrong turn", r.Project[0], ordinal, err)
			}
		}
	}
}
