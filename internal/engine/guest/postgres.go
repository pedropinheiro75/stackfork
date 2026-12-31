//go:build linux || darwin

package guest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/engine/image"
)

const (
	// PostgresManifest pins both the guest files and the matching disk profile.
	PostgresManifest  = "sha256:a1092dfa41349bb1e28e7b6b977df84175c67d78797bd8785336f836f88afb44"
	postgresInventory = "0c2dd5acf2c23e470046b955dfa8bff265e274870bb2229bb9549f531d1d58ee"
)

// StagePostgresBase prepares non-executable files for the arm64 guest.
// Supply stable private scratch and output parents outside the blobs and
// data volumes. Only a successful return transfers ownership to the caller.
func StagePostgresBase(ctx context.Context, blobs fs.FS, scratch, parent string) (string, error) {
	return stagePostgresBase(ctx, blobs, scratch, parent, PostgresManifest, postgresInventory)
}

func stagePostgresBase(ctx context.Context, blobs fs.FS, scratch, parent, pin, inventory string) (path string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	for _, dir := range []string{scratch, parent} {
		info, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", errors.New("expected private staging directory")
		}
	}
	root, err := os.MkdirTemp(parent, "postgres-")
	if err != nil {
		return "", err
	}
	defer func() {
		err = errors.Join(err, ctx.Err())
		if err != nil {
			path = ""
			err = errors.Join(err, os.RemoveAll(root))
		}
	}()
	work, err := os.MkdirTemp(scratch, "inspect-")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(work)) }()
	cache := filepath.Join(work, "cache")
	if err := os.Mkdir(cache, 0700); err != nil {
		return "", err
	}
	if err := image.Import(ctx, cache, blobs, pin); err != nil {
		return "", err
	}
	layers := filepath.Join(work, "layers")
	if err := os.Mkdir(layers, 0700); err != nil {
		return "", err
	}
	err = image.InspectLayer(ctx, cache, pin, 0, layers, func(src string) error {
		return copyPostgresBase(ctx, os.DirFS(src), root, inventory)
	})
	if err != nil {
		return "", err
	}
	etc := filepath.Join(root, "etc")
	if err := os.Mkdir(etc, 0700); err != nil {
		return "", err
	}
	for name, record := range map[string]string{
		"passwd": "postgres:x:1001:1001:PostgreSQL:/data:/bin/false\n",
		"group":  "postgres:x:1001:\n",
	} {
		if err := writePostgresFile(filepath.Join(etc, name), strings.NewReader(record)); err != nil {
			return "", err
		}
	}
	// Keep the staging root private even when guest directories need traversal.
	err = filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() && name != root {
			return os.Chmod(name, 0755)
		}
		return err
	})
	return root, err
}

func copyPostgresBase(ctx context.Context, src fs.FS, root, inventory string) error {
	sums := make(map[string]string)
	err := fs.WalkDir(src, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return errors.New("unexpected PostgreSQL file type")
		}
		dst := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return err
		}
		in, err := src.Open(name)
		if err != nil {
			return err
		}
		h := sha256.New()
		err = writePostgresFile(dst, io.TeeReader(in, h))
		sums[name] = fmt.Sprintf("%x", h.Sum(nil))
		return errors.Join(err, in.Close())
	})
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(sums)
	if err != nil {
		return err
	}
	if fmt.Sprintf("%x", sha256.Sum256(encoded)) != inventory {
		return errors.New("unexpected PostgreSQL file inventory")
	}
	return nil
}

func writePostgresFile(path string, src io.Reader) error {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0444)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, src)
	return errors.Join(err, out.Chmod(0444), out.Close())
}
