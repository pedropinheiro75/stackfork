//go:build darwin || linux

package dockerapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

type fixture struct {
	plan  composeplan.Plan
	store *recovery.Store
	ready recovery.Record
	gate  *wake.Gate
	boot  *session.Boot
	route relay.Route
}

func startFixture(t *testing.T, host *session.Host) fixture {
	t.Helper()
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.Chmod(dir, 0700))
	store, err := recovery.Open(dir)
	must(err)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	r, err := store.Create(recovery.Key{Volume: 1, Project: [32]byte{1}})
	must(err)
	for _, phase := range []recovery.Phase{recovery.Starting, recovery.Sleeping} {
		r, err = store.Update(r, phase)
		must(err)
	}
	gate, err := wake.Open(store, r.Key, 5*time.Second)
	must(err)
	t.Cleanup(gate.Interrupt)
	r, _, err = gate.Join(t.Context())
	must(err)
	must(gate.Ready(r))
	r.Phase = recovery.Ready
	route := relay.Route{Project: r.Project, Generation: r.Generation, Service: 1}
	boot, err := host.Begin(io.NopCloser(strings.NewReader("")), route)
	must(err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := boot.Retire(ctx); err != nil {
			t.Error(err)
		}
	})
	plan := composeplan.Plan{Project: "sf-sample", Services: []composeplan.Service{{Name: "api"}}}
	return fixture{plan, store, r, gate, boot, route}
}

func (f fixture) view(t *testing.T, running func(context.Context) error) http.Handler {
	t.Helper()
	h, err := LaunchView(f.plan, f.boot, f.route, f.gate, running)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func readView(ctx context.Context, h http.Handler, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", path, nil))
	return w
}

func listedID(t *testing.T, h http.Handler) string {
	t.Helper()
	w := readView(t.Context(), h, listPath)
	var rows []summary
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &rows) != nil || len(rows) != 1 || !idPattern.MatchString(rows[0].ID) || rows[0].Labels[projectLabel] != "sf-sample" || rows[0].Labels[serviceLabel] != "api" || rows[0].State != "running" || len(rows[0].Ports) != 0 || rows[0].Labels[hashLabel] != "" {
		t.Fatal(w)
	}
	return rows[0].ID
}

func unavailable(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != 503 || w.Header().Get("Cache-Control") != "no-store" || w.Body.String() != "{\"message\":\"guest service unavailable\"}\n" {
		t.Fatal(w)
	}
}

func TestInventoryDoesNotDelaySleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := startFixture(t, new(session.Host))
		view := f.view(t, func(context.Context) error { return nil })
		time.Sleep(time.Minute)
		listedID(t, view)
		if slept, err := f.gate.SleepIfIdle(time.Minute); err != nil || !slept {
			t.Fatal("inventory kept the launch awake", slept, err)
		}
		if w := readView(t.Context(), view, listPath); w.Code != http.StatusServiceUnavailable {
			t.Fatal("sleep left the view available", w.Code)
		}
	})
}

func TestLaunchView(t *testing.T) {
	for _, action := range []string{"sleep", "stop", "replace", "interrupt"} {
		t.Run(action, func(t *testing.T) {
			f := startFixture(t, &session.Host{})
			reads := 0
			h := f.view(t, func(context.Context) error { reads++; return nil })
			f.plan.Services[0].Name = "other"
			id := listedID(t, h)
			path := prefix + "/containers/" + id + "/json"
			w := readView(t.Context(), h, path)
			var got inspection
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.ID != id || !got.State.Running || got.Name != "/sf-sample-api-1" {
				t.Fatal(w)
			}
			var err error
			switch action {
			case "sleep":
				err = f.gate.Sleep()
			case "stop":
				err = f.gate.Stop()
			case "replace":
				_, err = f.store.Recover(f.ready.Key)
			case "interrupt":
				f.gate.Interrupt()
			}
			if err != nil {
				t.Fatal(err)
			}
			unavailable(t, readView(t.Context(), h, path))
			unavailable(t, readView(t.Context(), h, listPath))
			if reads != 2 {
				t.Fatal("unexpected observations", reads)
			}
		})
	}
}

func TestRetireDuringInspection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	host := new(session.Host)
	f := startFixture(t, host)
	started := make(chan struct{})
	block := false
	h := f.view(t, func(ctx context.Context) error {
		if block {
			close(started)
			<-ctx.Done()
		}
		return nil // A late success must not escape.
	})
	id := listedID(t, h)
	path := prefix + "/containers/" + id + "/json"
	block = true
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() { result <- readView(ctx, h, path) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := host.Suspend().Resume(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case w := <-result:
		unavailable(t, w)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	next := startFixture(t, host)
	active := next.view(t, func(context.Context) error { return nil })
	if next.route != f.route || listedID(t, active) == id || readView(ctx, active, path).Code != 404 {
		t.Fatal("restored generation reused a container ID")
	}
	unavailable(t, readView(ctx, h, listPath))
	unavailable(t, readView(ctx, h, path))
}

func TestLaunchRefusal(t *testing.T) {
	f := startFixture(t, &session.Host{})
	ok := func(context.Context) error { return nil }
	for _, edit := range []func(*fixture){
		func(f *fixture) { f.route.Service++ },
		func(f *fixture) { f.route.Project[0]++ },
		func(f *fixture) { f.route.Generation++ },
		func(f *fixture) { f.plan.Services = nil },
		func(f *fixture) { f.plan.Services = append(f.plan.Services, f.plan.Services[0]) },
		func(f *fixture) { f.boot = nil },
		func(f *fixture) { f.gate = nil },
	} {
		invalid := f
		edit(&invalid)
		if h, err := LaunchView(invalid.plan, invalid.boot, invalid.route, invalid.gate, ok); err == nil || h != nil {
			t.Fatal("accepted invalid launch")
		}
	}
	if h, err := LaunchView(f.plan, f.boot, f.route, f.gate, nil); err == nil || h != nil {
		t.Fatal("missing observation")
	}
	h := f.view(t, func(context.Context) error { return errors.New("private error") })
	unavailable(t, readView(t.Context(), h, listPath))
	for _, action := range []string{"client", "stop", "replace"} {
		t.Run(action, func(t *testing.T) {
			f := startFixture(t, &session.Host{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			called := false
			h := f.view(t, func(context.Context) error {
				called = true
				var err error
				switch action {
				case "client":
					cancel()
				case "stop":
					err = f.gate.Stop()
				case "replace":
					_, err = f.store.Recover(f.ready.Key)
				}
				if err != nil {
					t.Fatal(err)
				}
				return nil
			})
			unavailable(t, readView(ctx, h, listPath))
			if !called {
				t.Fatal("observation skipped")
			}
		})
	}
}

func TestLaunchJournalMismatch(t *testing.T) {
	f := startFixture(t, &session.Host{})
	for _, change := range []func(*relay.Route){
		func(r *relay.Route) { r.Generation++ },
		func(r *relay.Route) { r.Project[0]++ },
	} {
		other := f
		change(&other.route)
		boot, err := new(session.Host).Begin(io.NopCloser(strings.NewReader("")), other.route)
		if err != nil {
			t.Fatal(err)
		}
		other.boot = boot
		h := other.view(t, func(context.Context) error { t.Fatal("read from a different launch"); return nil })
		unavailable(t, readView(t.Context(), h, listPath))
		if err := boot.Retire(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
