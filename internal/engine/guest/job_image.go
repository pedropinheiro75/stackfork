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

// JobSHA256 binds the Linux arm64 program inside the image that JobPin covers.
const JobSHA256 = "a6eb5155aefd1dad3d2993fcdb7f72236b3a4bffc07e7e2345a2089b887996ef"

// JobImage holds only the verified program of the one-shot job.
type JobImage struct {
	program []byte
}

// LoadJobImage checks both pins and discards the extraction directory.
// Supply a private scratch parent outside the source blobs.
func LoadJobImage(ctx context.Context, blobs fs.FS, parent string) (JobImage, error) {
	var result JobImage
	if err := result.load(ctx, blobs, parent); err != nil {
		return JobImage{}, err
	}
	return result, nil
}

func (j *JobImage) load(ctx context.Context, blobs fs.FS, parent string) (err error) {
	dir, err := os.MkdirTemp(parent, "job-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	cache := filepath.Join(dir, "cache")
	if err := os.Mkdir(cache, 0700); err != nil {
		return err
	}
	if err := image.Import(ctx, cache, blobs, JobPin); err != nil {
		return err
	}
	return image.InspectLayer(ctx, cache, JobPin, 0, dir, func(path string) error {
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		if len(entries) != 1 || entries[0].Name() != "job" || !entries[0].Type().IsRegular() {
			return errors.New("unexpected job layer entries")
		}
		program, err := os.ReadFile(filepath.Join(path, "job"))
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(program)) != JobSHA256 {
			return errors.New("unexpected job contents")
		}
		j.program = program
		return nil
	})
}
