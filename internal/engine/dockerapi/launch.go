//go:build darwin || linux

package dockerapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/engine/session"
	"github.com/pedropinheiro75/stackfork/internal/engine/wake"
)

// LaunchView exposes one service from an already admitted plan. The
// supervisor owns the mapping from plan to route. It must create one
// view per launch and supply a concurrent, context-aware check that
// returns nil only while this boot's service is running.
func LaunchView(plan composeplan.Plan, boot *session.Boot, route relay.Route, gate *wake.Gate, running func(context.Context) error) (http.Handler, error) {
	if len(plan.Services) != 1 || route.Service != 1 || gate == nil || running == nil || boot == nil || !boot.Allows(route) {
		return nil, errSnapshot
	}
	// A restored journal can repeat the project and generation. Keep
	// the ID local to this view even in that case.
	var id [32]byte
	rand.Read(id[:])
	row := Container{Project: plan.Project, Service: plan.Services[0].Name, ID: hex.EncodeToString(id[:]), Running: true}
	check := func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		return boot.Run(ctx, route, func(ctx context.Context) error {
			verify := func(ctx context.Context, record recovery.Record) error {
				if record.Project != route.Project || record.Generation != route.Generation || record.Phase != recovery.Ready {
					return recovery.ErrStale
				}
				return ctx.Err()
			}
			err := gate.Dispatch(ctx, func(ctx context.Context, record recovery.Record) error {
				if err := verify(ctx, record); err != nil {
					return err
				}
				return running(ctx)
			})
			if err != nil {
				return err
			}
			// The observation can finish after a stop or replacement.
			// Recheck the journal before releasing the response.
			return gate.Dispatch(ctx, verify)
		})
	}
	return projectView(plan.Project, []Container{row}, check)
}
