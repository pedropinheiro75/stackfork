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

// ApplicationPin covers the exact manifest, including the descriptor of
// the fixed entry point, user and environment. Never interpret image commands.
const ApplicationPin = "sha256:5633d84c4225fe0c3c16dcc5c9bc46c24427160c22acd26e4979ab1b5a0ef94c"

// Application retains only private copies of the two approved files.
type Application struct {
	program, label []byte
}

const executableSHA256 = "3f4963efc278b06f50aaebdb48bd8175a5447329634590e30d42f5db6c54c8aa"

// LoadApplication accepts only the built-in test image. Supply a private
// scratch parent outside the source blobs.
func LoadApplication(ctx context.Context, blobs fs.FS, parent string) (Application, error) {
	dir, err := os.MkdirTemp(parent, "app-")
	if err != nil {
		return Application{}, err
	}
	var app Application
	cache := filepath.Join(dir, "cache")
	err = os.Mkdir(cache, 0700)
	if err == nil {
		err = image.Import(ctx, cache, blobs, ApplicationPin)
	}
	if err == nil {
		err = image.InspectLayer(ctx, cache, ApplicationPin, 0, dir, func(path string) error {
			entries, err := os.ReadDir(path)
			if err != nil {
				return err
			}
			if len(entries) != 2 || entries[0].Name() != "api" || entries[1].Name() != "label" ||
				!entries[0].Type().IsRegular() || !entries[1].Type().IsRegular() {
				return errors.New("unexpected API layer entries")
			}
			app.program, err = os.ReadFile(filepath.Join(path, "api"))
			if err != nil {
				return err
			}
			app.label, err = os.ReadFile(filepath.Join(path, "label"))
			if err != nil {
				return err
			}
			if string(app.label) != "api" || fmt.Sprintf("%x", sha256.Sum256(app.program)) != executableSHA256 {
				return errors.New("unexpected API contents")
			}
			return nil
		})
	}
	if err = errors.Join(err, os.RemoveAll(dir)); err != nil {
		return Application{}, err
	}
	return app, nil
}
