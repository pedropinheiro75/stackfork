//go:build enginevm

package apple

import (
	"context"
	"io"
	"net"
	"path/filepath"

	"github.com/pedropinheiro75/stackfork/internal/engine/dockerapi"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// helloFileLimit applies to each of the three files. The official ones have
// less than 4 KiB.
const helloFileLimit = 64 << 10

// ServeHello is ServeJob for the official hello-world image. blobs is a
// directory with its three files, which the build doesn't include. The guest
// checks the image again and runs its program unchanged.
func ServeHello(ctx context.Context, bundle, kernel, blobs, endpoint string, out io.Writer, handoff net.Conn) error {
	return serveBoot(ctx, bundle, endpoint, out, handoff, newHelloJob, func(ctx context.Context, files *jobDir) (*jobBoot, error) {
		return packHello(ctx, files, kernel, blobs, guest.HelloBlobs())
	})
}

func newHelloJob(ctx context.Context, run func(context.Context) (dockerapi.Result, error)) (dockerJob, error) {
	return dockerapi.NewHelloJob(ctx, run)
}

// packHello packs the image whose files have these names. The first one is the
// manifest.
func packHello(ctx context.Context, bundle *jobDir, kernel, blobs string, names [3]string) (*jobBoot, error) {
	return packBoot(ctx, bundle, kernel, "hello", "sha256:"+names[0], func(*jobDir) ([]appFile, error) {
		return readHello(ctx, blobs, names)
	})
}

// readHello reads each file once and checks it against its name. A link in any
// part of the path, a pipe or a large file is refused. The guest gets these
// bytes under fixed names, and never the path.
func readHello(ctx context.Context, blobs string, names [3]string) ([]appFile, error) {
	if !filepath.IsAbs(blobs) || filepath.Clean(blobs) != blobs {
		return nil, errBootFile
	}
	entries := []appFile{{name: "application/"}}
	for _, name := range names {
		body, err := readPinned(ctx, blobs, name, name, helloFileLimit)
		if err != nil {
			return nil, err
		}
		entries = append(entries, appFile{"application/" + name, body})
	}
	return entries, nil
}
