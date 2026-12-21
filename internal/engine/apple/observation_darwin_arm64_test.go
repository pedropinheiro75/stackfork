//go:build enginevm

package apple

import (
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
)

func TestInventorySleep(t *testing.T) {
	t.Run("reply", func(t *testing.T) { observeDuringSleep(t, false) })
	t.Run("stalled", func(t *testing.T) { observeDuringSleep(t, true) })
}

func observeDuringSleep(t *testing.T, stalled bool) {
	dir, sleep, peer := newJournal(t, [32]byte{1})
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		g := new(readiness)
		g.prepareLaunch(t, dir, sleep, peer)
		gate := g.launch.gate
		r, first, err := gate.Join(ctx)
		if err != nil || !first || r != g.launch.expected {
			t.Fatal(r, first, err)
		}
		if err := gate.Ready(r); err != nil {
			t.Fatal(err)
		}

		a, b := net.Pipe()
		defer a.Close()
		key := control.NewKey()
		held, release := make(chan struct{}), make(chan struct{})
		done := make(chan error, 1)
		go func() {
			n := 0
			done <- control.Serve(ctx, b, key, func() control.Status {
				n++
				if n == 2 { // The first status belongs to Connect.
					close(held)
					select {
					case <-release:
					case <-ctx.Done():
					}
				}
				if n > 2 {
					return control.Status{Running: 1, MemoryBytes: 1}
				}
				return control.Status{Running: 2, MemoryBytes: 1}
			})
		}()
		client, err := control.Connect(ctx, a, key)
		if err != nil {
			t.Fatal(err)
		}
		route := relay.Route{Project: r.Project, Generation: r.Generation, Service: 1}
		boot, err := new(session.Host).Begin(client, route)
		if err != nil {
			t.Fatal(err)
		}
		defer boot.Retire(ctx)
		plan := composeplan.Plan{Project: "sf-sample", Services: []composeplan.Service{{Name: "api"}}}
		v := new(launchInventory)
		start := time.Now()
		view, err := dockerapi.LaunchView(plan, boot, route, gate, v.running(client))
		if err != nil {
			t.Fatal(err)
		}
		read := func(result chan<- int) {
			w := httptest.NewRecorder()
			view.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, containers+"json", nil))
			result <- w.Code
		}
		result := make(chan int, 1)
		go read(result)
		select {
		case <-held:
		case code := <-result:
			t.Fatal("missing observation", code)
		}
		queued := make(chan int, 1)
		go read(queued)
		synctest.Wait()
		time.Sleep(time.Second)
		if ok, err := gate.SleepIfIdle(time.Second); !ok || err != nil {
			t.Fatal(ok, err)
		}
		synctest.Wait()
		select {
		case code := <-queued:
			if code != http.StatusServiceUnavailable || v.observations.Load() != 1 {
				t.Fatal("queued read reached the guest", code, v.observations.Load())
			}
		default:
			close(release)
			t.Fatal("queued read outlived the launch")
		}
		if stalled {
			code := <-result
			close(release)
			if code != http.StatusServiceUnavailable || time.Since(start) != 3*time.Second {
				t.Fatal("unexpected stalled observation", code, time.Since(start))
			}
			if err := <-done; err == nil {
				t.Fatal("stalled exchange did not close")
			}
			return
		}
		close(release)
		if code := <-result; code != http.StatusServiceUnavailable {
			t.Fatal("stale inventory", code)
		}
		if s, err := client.Status(ctx); err != nil || s.Running != 1 {
			t.Fatal("lost peer status after sleep", s, err)
		}
		if err := client.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	})
}
