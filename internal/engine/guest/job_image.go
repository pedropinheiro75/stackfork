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

// JobImage holds only the verified program of one approved image.
type JobImage struct {
	name    string // of the only file in the image
	program []byte
}

// LoadJobImage checks both pins and discards the extraction directory.
// Supply a private scratch parent outside the source blobs.
func LoadJobImage(ctx context.Context, blobs fs.FS, parent string) (JobImage, error) {
	return loadJobImage(ctx, blobs, parent, "job", JobPin, JobSHA256)
}

// LoadHelloImage does the same for the official hello-world image.
func LoadHelloImage(ctx context.Context, blobs fs.FS, parent string) (JobImage, error) {
	return loadJobImage(ctx, blobs, parent, helloProgram, helloPin, helloSHA256)
}

func loadJobImage(ctx context.Context, blobs fs.FS, parent, name, pin, sum string) (JobImage, error) {
	result := JobImage{name: name}
	if err := result.load(ctx, blobs, parent, pin, sum); err != nil {
		return JobImage{}, err
	}
	return result, nil
}

func (j *JobImage) load(ctx context.Context, blobs fs.FS, parent, pin, sum string) (err error) {
	dir, err := os.MkdirTemp(parent, "job-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	cache := filepath.Join(dir, "cache")
	if err := os.Mkdir(cache, 0700); err != nil {
		return err
	}
	if err := image.Import(ctx, cache, blobs, pin); err != nil {
		return err
	}
	return image.InspectLayer(ctx, cache, pin, 0, dir, func(path string) error {
		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}
		if len(entries) != 1 || entries[0].Name() != j.name || !entries[0].Type().IsRegular() {
			return errors.New("unexpected job layer entries")
		}
		program, err := os.ReadFile(filepath.Join(path, j.name))
		if err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(program)) != sum {
			return errors.New("unexpected job contents")
		}
		j.program = program
		return nil
	})
}
