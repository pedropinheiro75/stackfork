package pgtrial

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
)

// Visits supplies one request at a time under the session deadline.
// Ready checks the initial count before accepting traffic. Next returns
// false, nil for a clean stop. Reply completes the last accepted request.
// All three methods must honor cancellation.
type Visits interface {
	Ready(context.Context, int64) error
	Next(context.Context) (bool, error)
	Reply(context.Context, int64) error
}

const (
	countVisits  = "SELECT count(*) FROM public.visits;\n"
	createVisits = "CREATE TABLE public.visits (visited_at timestamptz NOT NULL DEFAULT now());\n" + countVisits
	recordVisit  = "BEGIN;\nINSERT INTO public.visits DEFAULT VALUES;\nCOMMIT;\n" +
		"SELECT 'committed', count(*) FROM public.visits;\n"
)

// ServeVisits runs the counter under an exclusive lease. Set fresh only
// when initializing a new project. Reopening never creates a missing table.
// A failed request may have committed. Never replay it.
func ServeVisits(ctx context.Context, server Runtime, fresh bool, app Visits) error {
	if app == nil {
		return errors.New("missing visit stream")
	}
	return withServer(ctx, server, func(client clientFunc) error {
		sql := countVisits
		if fresh {
			sql = createVisits
		}
		reply, err := client(sql)
		if err != nil {
			return err
		}
		total, err := strconv.ParseInt(strings.TrimSuffix(reply, "\n"), 10, 64)
		if err != nil || total < 0 || reply != strconv.FormatInt(total, 10)+"\n" || fresh && total != 0 {
			return errors.New("invalid initial visit count")
		}
		if app.Ready(ctx, total) != nil {
			return errors.New("visit readiness failed")
		}
		for {
			if err := expired(ctx); err != nil {
				return err
			}
			next, err := app.Next(ctx)
			if err != nil {
				return errors.New("visit request failed")
			}
			if !next {
				return nil
			}
			if total == math.MaxInt64 {
				return errors.New("visit count exhausted")
			}
			reply, err := client(recordVisit)
			if err != nil {
				return err
			}
			total++
			if reply != "committed|"+strconv.FormatInt(total, 10)+"\n" {
				return errors.New("unexpected visit receipt")
			}
			if app.Reply(ctx, total) != nil {
				return errors.New("visit reply failed")
			}
		}
	})
}
