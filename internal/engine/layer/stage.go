// Package layer stages a restricted, non-executable subset of a verified
// Linux image layer. It never overlays existing files or publishes a rootfs.
package layer

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type budget struct {
	bytes, file           int64
	entries, nodes, depth int
}

var maximum = budget{bytes: 256 << 20, file: 64 << 20, entries: 8192, nodes: 16384, depth: 32}
var unsupported = errors.New("unsupported or invalid image layer")

// Stage consumes an uncompressed local stream with a previously verified
// diff ID. The caller owns the private parent and the returned directory.
// Only a successful return transfers ownership. Never discover layers by
// scanning the parent, as crashes can leave incomplete scratch directories.
func Stage(ctx context.Context, parent string, src io.Reader, diffID [32]byte) (string, error) {
	return stage(ctx, parent, src, diffID, maximum)
}

func stage(ctx context.Context, parent string, src io.Reader, want [32]byte, b budget) (path string, err error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	info, err := os.Lstat(parent)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", unsupported
	}
	dir, err := os.MkdirTemp(parent, ".layer-")
	if err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.RemoveAll(dir))
		}
	}()
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	stream := &io.LimitedReader{R: io.TeeReader(input{ctx, src}, h), N: b.bytes + 1}
	err = unpack(root, stream, b)
	err = errors.Join(err, root.Close(), ctx.Err())
	if err != nil {
		return "", err
	}
	if stream.N == 0 || !bytes.Equal(h.Sum(nil), want[:]) {
		return "", unsupported
	}
	return dir, nil
}

type input struct {
	ctx context.Context
	r   io.Reader
}

func (i input) Read(p []byte) (int, error) {
	if err := i.ctx.Err(); err != nil {
		return 0, err
	}
	return i.r.Read(p)
}

func unpack(root *os.Root, stream *io.LimitedReader, b budget) error {
	tr := tar.NewReader(stream)
	seen := make(map[string]bool)
	dirs := make(map[string]bool)
	var expected int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			// archive/tar also accepts a bare EOF. Require exactly the
			// two terminal blocks and reject concatenated archives.
			if b.bytes+1-stream.N != expected+1024 {
				return unsupported
			}
			var extra [1]byte
			if _, err := io.ReadFull(stream, extra[:]); err != io.EOF {
				return unsupported
			}
			return nil
		}
		if err != nil {
			return err
		}
		if b.entries == 0 || h.Format != tar.FormatUSTAR || h.Mode & ^int64(0777) != 0 ||
			h.Size < 0 || h.Size > b.file || h.Linkname != "" {
			return unsupported
		}
		b.entries--
		expected += 512 + ((h.Size+511)/512)*512
		name := h.Name
		switch h.Typeflag {
		case tar.TypeDir:
			if h.Size != 0 {
				return unsupported
			}
			name = strings.TrimSuffix(name, "/")
		case tar.TypeReg:
		default:
			return unsupported
		}
		if len(name) > 256 || name == "." || !fs.ValidPath(name) || seen[name] || strings.ContainsAny(name, "\\:\x00") {
			return unsupported
		}
		seen[name] = true
		parts := strings.Split(name, "/")
		if len(parts) > b.depth {
			return unsupported
		}
		var local string
		for i, part := range parts {
			if strings.HasPrefix(part, ".wh.") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
				return unsupported
			}
			local = filepath.Join(local, part)
			if dirs[local] {
				if i == len(parts)-1 && h.Typeflag != tar.TypeDir {
					return unsupported
				}
				continue
			}
			if b.nodes == 0 {
				return unsupported
			}
			b.nodes--
			if i == len(parts)-1 && h.Typeflag == tar.TypeReg {
				f, err := root.OpenFile(local, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
				if err != nil {
					return err
				}
				_, err = io.CopyN(f, tr, h.Size)
				if err = errors.Join(err, f.Close()); err != nil {
					return err
				}
				continue
			}
			// Do not accept EEXIST. This also rejects spelling aliases on
			// filesystems that fold case or normalize Unicode.
			if err := root.Mkdir(local, 0700); err != nil {
				return err
			}
			dirs[local] = true
		}
	}
}
