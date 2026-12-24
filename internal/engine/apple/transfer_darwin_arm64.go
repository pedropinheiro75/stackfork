//go:build enginevm

package apple

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ErrHandoff reports invalid input before claiming a port or disk.
var ErrHandoff = errors.New("invalid guest handoff")

type cycleRequest struct {
	handoff     string
	checkpoint  *trialCheckpoint
	rehearse    bool
	repeat      bool
	autoIdle    bool
	recoverable bool
	readURL     bool
}

// HandoffOptions selects the optional second idle shutdown and the
// lifetime of the read address. These choices leave write admission unchanged.
type HandoffOptions struct {
	Recoverable     bool
	ReadURL         bool
	CheckpointAfter uint32
}

// HandoffPrepared consumes one synthetic application value from an
// explicit caller. It never contacts Docker or mounts its volume.
// A recoverable transfer offers a receipt after a second idle shutdown.
func HandoffPrepared(ctx context.Context, root, base, bundle, kernel string, out io.Writer, entry string, opts HandoffOptions) (string, error) {
	if entry == "" || len(entry) > 256 {
		return "", ErrHandoff
	}
	repeat := opts.Recoverable || opts.ReadURL
	var checkpoint trialCheckpoint
	if n := opts.CheckpointAfter; n != 0 {
		if n < 2 || !opts.ReadURL || opts.Recoverable {
			return "", ErrHandoff
		}
		checkpoint.generation = uint64(n) + 2
	}
	err := runPrepared(ctx, root, base, bundle, kernel, out, &cycleRequest{
		checkpoint:  &checkpoint,
		handoff:     entry,
		repeat:      repeat,
		autoIdle:    repeat,
		recoverable: opts.Recoverable,
		readURL:     opts.ReadURL,
	})
	if err != nil {
		return "", err
	}
	return checkpoint.code, nil
}

// Match the canonical prefix from the checked preparation. No input
// field can choose a project, service or port.
func (p preparedAPI) handoffValue(entry string) (string, error) {
	port := p.manifest.Ports[0]
	prefix := fmt.Sprintf("%s %s %d %d ", p.manifest.Project, port.Service, port.Host, port.Target)
	value, ok := strings.CutPrefix(entry, prefix)
	if !ok || len(value) != 33 || value[32] != '\n' {
		return "", ErrHandoff
	}
	raw, err := hex.DecodeString(value[:32])
	if err != nil || hex.EncodeToString(raw) != value[:32] {
		return "", ErrHandoff
	}
	return value[:32], nil
}
