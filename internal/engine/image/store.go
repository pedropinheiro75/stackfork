// Package image verifies a pinned Linux arm64 OCI manifest and its blobs.
// The caller owns the private directory and supplies the trusted digest.
// Import never extracts, executes or fetches content.
package image

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

const (
	manifestType = "application/vnd.oci.image.manifest.v1+json"
	configType   = "application/vnd.oci.image.config.v1+json"
	tarType      = "application/vnd.oci.image.layer.v1.tar"
	gzipType     = tarType + "+gzip"
	maxJSON      = 1 << 20
)

var (
	validDigest = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	invalid     = errors.New("unsupported or invalid image content")
	defaults    = limits{stored: 512 << 20, expanded: 1 << 30}
)

type limits struct{ stored, expanded int64 }

type descriptor struct {
	MediaType   string            `json:"mediaType"`
	Digest      string            `json:"digest"`
	Size        int64             `json:"size"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type manifest struct {
	Version     int               `json:"schemaVersion"`
	MediaType   string            `json:"mediaType"`
	Config      descriptor        `json:"config"`
	Layers      []descriptor      `json:"layers"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

type config struct {
	OS      string `json:"os"`
	Arch    string `json:"architecture"`
	Variant string `json:"variant,omitempty"`
	Root    struct {
		Type string   `json:"type"`
		IDs  []string `json:"diff_ids"`
	} `json:"rootfs"`
}

// Import expects a local source rooted at blobs/sha256. The root directory
// must already exist and be private to the caller. Only the digest directory
// denotes a complete import. Never treat staging directories as images.
func Import(ctx context.Context, root string, src fs.FS, pin string) error {
	return store(ctx, root, src, pin, defaults)
}

func store(ctx context.Context, root string, src fs.FS, pin string, b limits) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validDigest.MatchString(pin) {
		return invalid
	}
	info, err := os.Lstat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return invalid
	}
	final := filepath.Join(root, pin[7:])
	check := func() error {
		fi, err := os.Lstat(final)
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return invalid
		}
		_, err = verify(ctx, os.DirFS(final), "", pin, b)
		return err
	}
	if _, err := os.Lstat(final); err == nil {
		return check()
	} else if !os.IsNotExist(err) {
		return err
	}
	stage, err := os.MkdirTemp(root, ".import-")
	if err != nil {
		return err
	}
	defer func() {
		if stage != "" {
			err = errors.Join(err, os.RemoveAll(stage))
		}
	}()
	if _, err := verify(ctx, src, stage, pin, b); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(stage, final); err != nil {
		// Another importer may have won the race.
		if _, statErr := os.Lstat(final); statErr != nil {
			return err
		}
		return check()
	}
	stage = ""
	return nil
}

type verifiedLayer struct {
	name, kind, diffID string
}

func verify(ctx context.Context, src fs.FS, stage, pin string, b limits) ([]verifiedLayer, error) {
	var m manifest
	if err := metadata(ctx, src, stage, pin, -1, &m); err != nil {
		return nil, err
	}
	if m.Version != 2 || m.MediaType != manifestType || m.Config.MediaType != configType ||
		m.Config.Size <= 0 || len(m.Layers) == 0 || len(m.Layers) > 64 {
		return nil, invalid
	}
	var c config
	if err := metadata(ctx, src, stage, m.Config.Digest, m.Config.Size, &c); err != nil {
		return nil, err
	}
	if c.OS != "linux" || c.Arch != "arm64" || (c.Variant != "" && c.Variant != "v8") ||
		c.Root.Type != "layers" || len(c.Root.IDs) != len(m.Layers) {
		return nil, invalid
	}
	local := src
	if stage != "" {
		local = os.DirFS(stage)
	}
	var verified []verifiedLayer
	seen := map[string]int64{}
	for i, d := range m.Layers {
		if (d.MediaType != tarType && d.MediaType != gzipType) || d.Size <= 0 || d.Size > b.stored ||
			!validDigest.MatchString(d.Digest) || !validDigest.MatchString(c.Root.IDs[i]) {
			return nil, invalid
		}
		b.stored -= d.Size
		name := d.Digest[7:]
		if size, ok := seen[name]; ok {
			if size != d.Size {
				return nil, invalid
			}
		} else {
			if err := copyBlob(ctx, src, stage, d.Digest, d.Size, io.Discard); err != nil {
				return nil, err
			}
			seen[name] = d.Size
		}
		// Even repeated layers count toward the total expansion budget.
		n, err := diffID(ctx, local, name, d.MediaType, c.Root.IDs[i], b.expanded)
		if err != nil {
			return nil, err
		}
		b.expanded -= n
		verified = append(verified, verifiedLayer{name, d.MediaType, c.Root.IDs[i]})
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return verified, nil
}

func metadata(ctx context.Context, src fs.FS, stage, sum string, size int64, v any) error {
	if !validDigest.MatchString(sum) || size > maxJSON {
		return invalid
	}
	var data bytes.Buffer
	if err := copyBlob(ctx, src, stage, sum, size, &data); err != nil {
		return err
	}
	if !uniqueKeys(data.Bytes()) {
		return invalid
	}
	dec := json.NewDecoder(&data)
	if _, ok := v.(*manifest); ok {
		// Reject inline data, external URLs, subjects and artifact manifests.
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(v); err != nil {
		return invalid
	}
	return nil
}

// copyBlob hashes the exact bytes saved in staging. An empty stage checks
// already committed content in place.
func copyBlob(ctx context.Context, src fs.FS, stage, sum string, size int64, out io.Writer) error {
	name := sum[7:]
	info, err := fs.Lstat(src, name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() < 1 {
		return invalid
	}
	if size < 0 {
		size = info.Size()
		if size > maxJSON {
			return invalid
		}
	}
	if info.Size() != size {
		return invalid
	}
	in, err := src.Open(name)
	if err != nil {
		return err
	}
	defer in.Close()
	var f *os.File
	if stage != "" {
		f, err = os.OpenFile(filepath.Join(stage, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		out = io.MultiWriter(out, f)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(reader{ctx, in}, size+1))
	if f != nil {
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		return err
	}
	if n != size || fmt.Sprintf("sha256:%x", h.Sum(nil)) != sum {
		return invalid
	}
	return nil
}

func readLayer(ctx context.Context, src fs.FS, name, kind string, consume func(io.Reader) error) error {
	f, err := src.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	var r io.Reader = reader{ctx, f}
	if kind == gzipType {
		z, err := gzip.NewReader(r)
		if err != nil {
			return err
		}
		defer z.Close()
		r = z
	}
	return consume(reader{ctx, r})
}

func diffID(ctx context.Context, src fs.FS, name, kind, want string, left int64) (int64, error) {
	h := sha256.New()
	var n int64
	err := readLayer(ctx, src, name, kind, func(r io.Reader) error {
		var err error
		n, err = io.Copy(h, io.LimitReader(r, left+1))
		return err
	})
	if err != nil {
		return 0, err
	}
	if n == 0 || n > left || fmt.Sprintf("sha256:%x", h.Sum(nil)) != want {
		return 0, invalid
	}
	return n, nil
}

type reader struct {
	ctx context.Context
	r   io.Reader
}

func (r reader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
