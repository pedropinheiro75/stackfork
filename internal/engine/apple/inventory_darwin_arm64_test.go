//go:build enginevm

package apple

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
)

type launchInventory struct {
	plan         composeplan.Plan
	previous     *launchInventory
	view         http.Handler
	id           string
	observations atomic.Uint32
}

const containers = "/v1.51/containers/"

func (v *launchInventory) read(t *testing.T, ctx context.Context, path string, want int) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	v.view.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, containers+path, nil))
	if w.Code != want {
		t.Fatalf("inventory returned %d, want %d", w.Code, want)
	}
	if want != http.StatusOK && (strings.Contains(w.Body.String(), v.id) || strings.Contains(w.Body.String(), v.plan.Project)) {
		t.Fatal("refused inventory response disclosed the launch")
	}
	return w.Body.Bytes()
}

func (v *launchInventory) running(client *control.Client) func(context.Context) error {
	// Keep waiting reads cancellable while this view has a poll in flight.
	slot := make(chan struct{}, 1)
	return func(ctx context.Context) error {
		deadline := time.Now().Add(3 * time.Second)
		select {
		case slot <- struct{}{}:
			defer func() { <-slot }()
		case <-ctx.Done():
			return ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// Cancelling an exchange closes the shared control stream.
		// Drain a started exchange, then discard a retired view's result.
		poll, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
		defer cancel()
		v.observations.Add(1)
		status, err := client.Status(poll)
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if status.Running != 2 || status.MemoryBytes == 0 {
			return control.ErrProtocol
		}
		return nil
	}
}

// The API and its peer are the only two jobs. Guest init checks the
// executable while both are present. A replacement needs a fresh view.
func (v *launchInventory) checkRunning(t *testing.T, ctx context.Context, g *readiness, client *control.Client) {
	t.Helper()
	h, err := dockerapi.LaunchView(v.plan, g.connection.Load().boot, relayRoute(g.route), g.launch.gate, v.running(client))
	if err != nil {
		t.Fatal(err)
	}
	v.view = h
	name := v.plan.Project + "-" + v.plan.Services[0].Name + "-1"
	var rows []struct {
		ID, State string
		Names     []string
	}
	if err := json.Unmarshal(v.read(t, ctx, "json", 200), &rows); err != nil || len(rows) != 1 || rows[0].State != "running" || len(rows[0].Names) != 1 || rows[0].Names[0] != "/"+name {
		t.Fatal("missing running API in inventory", err)
	}
	v.id = rows[0].ID
	if _, err := hex.DecodeString(v.id); err != nil || len(v.id) != 64 {
		t.Fatal("invalid API container ID")
	}
	var inspected struct {
		ID, Name string
		State    struct{ Running bool }
	}
	if err := json.Unmarshal(v.read(t, ctx, v.id+"/json", 200), &inspected); err != nil || inspected.ID != v.id || inspected.Name != "/"+name || !inspected.State.Running || v.observations.Load() != 2 {
		t.Fatal("inspection did not confirm the running API", err)
	}
	if v.previous != nil {
		v.previous.checkRetired(t, ctx)
		v.read(t, ctx, v.previous.id+"/json", 404)
	}
}

func awaitAPILoss(t *testing.T, ctx context.Context, client *control.Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for {
		s, err := client.Status(ctx)
		if err != nil {
			t.Fatal("waiting for API exit", err)
		}
		if s.Running == 1 && s.MemoryBytes != 0 && s.MemoryBytes <= 512<<20 {
			return
		}
		if s.Running != 2 || s.MemoryBytes == 0 || s.MemoryBytes > 512<<20 {
			t.Fatal("unexpected status during API exit", s)
		}
		select {
		case <-ctx.Done():
			t.Fatal("API exit not observed")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (v *launchInventory) checkLost(t *testing.T, ctx context.Context) {
	t.Helper()
	before := v.observations.Load()
	v.read(t, ctx, "json", 503)
	v.read(t, ctx, v.id+"/json", 503)
	if v.observations.Load() != before+2 {
		t.Fatal("missing live observations after API exit")
	}
}

func (v *launchInventory) checkRetired(t *testing.T, ctx context.Context) {
	t.Helper()
	before := v.observations.Load()
	v.read(t, ctx, "json", 503)
	v.read(t, ctx, v.id+"/json", 503)
	if v.observations.Load() != before {
		t.Fatal("retired inventory queried the guest")
	}
}
