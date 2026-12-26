//go:build linux || enginevm

package guest

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/pedropinheiro75/stackfork/internal/engine/image"
)

// StatusSHA256 and StatusPin bind the Linux arm64 program and the exact
// two-file image separately from the API fixture.
const StatusSHA256 = "b90cf30c45e0dcb43b9cead70ade75399ce04305a752c8e1487911cfd2f2e972"
const StatusPin = "sha256:e23ec8c8e18386daf07e93ab818134950c8473993d86ed5aefede56ed1a7d001"

// VerifyStatusImage checks the status candidate without returning executable
// content to the API launcher. Supply a private scratch parent outside blobs.
func VerifyStatusImage(ctx context.Context, blobs fs.FS, parent string) error {
	_, err := LoadStatusImage(ctx, blobs, parent)
	return err
}

// StatusImage holds only a verified status program. It cannot launch an API.
type StatusImage struct {
	program []byte
}

// LoadStatusImage checks both pins and discards the extraction directory.
func LoadStatusImage(ctx context.Context, blobs fs.FS, parent string) (StatusImage, error) {
	var result StatusImage
	if err := result.load(ctx, blobs, parent); err != nil {
		return StatusImage{}, err
	}
	return result, nil
}

func (s *StatusImage) load(ctx context.Context, blobs fs.FS, parent string) (err error) {
	dir, err := os.MkdirTemp(parent, "status-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	cache := filepath.Join(dir, "cache")
	if err := os.Mkdir(cache, 0700); err != nil {
		return err
	}
	if err := image.Import(ctx, cache, blobs, StatusPin); err != nil {
		return err
	}
	return image.InspectLayer(ctx, cache, StatusPin, 0, dir, func(path string) error {
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		if len(entries) != 2 || entries[0].Name() != "label" || entries[1].Name() != "status" ||
			!entries[0].Type().IsRegular() || !entries[1].Type().IsRegular() {
			return errors.New("unexpected status layer entries")
		}
		label, err := os.ReadFile(filepath.Join(path, "label"))
		if err != nil {
			return err
		}
		program, err := os.ReadFile(filepath.Join(path, "status"))
		if err != nil {
			return err
		}
		if string(label) != "status" || fmt.Sprintf("%x", sha256.Sum256(program)) != StatusSHA256 {
			return errors.New("unexpected status contents")
		}
		s.program = program
		return nil
	})
}
