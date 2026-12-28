//go:build enginevm

package apple

import (
	"context"
	"io"
)

// ServePairVerify is ServePairReopen without a client. It publishes no URL and
// opens no route, so both reserved ports close every connection. The host reads
// both values itself from one new guest on a private copy, once and in the order
// of the guest, with the checks of a visit around each read.
//
// It returns nil only after both verified reads, a clean end of the guest, the
// detached and removed copy, both closed ports and a last check of the saved files.
// It accepts only the files of a finished trial and writes nothing under either
// preparation, whatever the outcome. So it can show that a pair is finished after
// the result of a trial was lost, but not which call finished it. It never finishes,
// repeats or repairs a trial.
func ServePairVerify(ctx context.Context, inputs [2]PairInput, bundle, kernel string) error {
	return newPairTrial().verify(ctx, inputs, bundle, kernel)
}

func (t pairTrial) verify(ctx context.Context, inputs [2]PairInput, bundle, kernel string) error {
	return t.serveSaved(ctx, inputs, bundle, kernel, io.Discard, func(ctx context.Context, source *pairSource, server *pairServer) error {
		// This uses neither the routes nor the output.
		return t.readCopy(ctx, source, bundle, kernel, server.readBoth)
	})
}
