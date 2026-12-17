package image

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/pedropinheiro75/stackfork/internal/engine/layer"
)

// InspectLayer rechecks a cached image and stages one layer by manifest
// position. The caller owns stable, private cache and scratch directories.
// The trusted visitor may read the directory only during the call.
func InspectLayer(ctx context.Context, cache, pin string, index int, scratch string, visit func(string) error) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validDigest.MatchString(pin) || index < 0 || index >= 64 || visit == nil {
		return invalid
	}
	dir := filepath.Join(cache, pin[7:])
	for _, name := range []string{cache, dir} {
		info, err := os.Lstat(name)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return invalid
		}
	}
	src := os.DirFS(dir)
	layers, err := verify(ctx, src, "", pin, defaults)
	if err != nil {
		return err
	}
	if index >= len(layers) {
		return invalid
	}
	selected := layers[index]
	var want [sha256.Size]byte
	if _, err := hex.Decode(want[:], []byte(selected.diffID[7:])); err != nil {
		return err
	}
	var path string
	err = readLayer(ctx, src, selected.name, selected.kind, func(r io.Reader) error {
		var err error
		path, err = layer.Stage(ctx, scratch, r, want)
		return err
	})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(path)) }()
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.Join(visit(path), ctx.Err())
}
