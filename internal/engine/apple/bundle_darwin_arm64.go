//go:build enginevm

package apple

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

// The trusted local build sets these only after it has checked the
// launcher signature and entitlement. A plain go build has neither pin.
var initPin, launcherPin string

var errBootFile = errors.New("invalid guest boot input")

var inputs = map[string]string{
	"overlay.ko":                           "8dd1af6df589f24026cad0e7729ce50cc397b9a3301bf442af425194c2f48a9e",
	"Image":                                "0c57da85c644612106cba32d3528151c73b752ad72eb0f20b898f677406e5e65",
	"virtio-rng.ko":                        "d87d08cc52d2220cff1f53e53555e3229e3cffa0f53956e7b0c6fd85ff56a06b",
	"vsock.ko":                             "42743fb94d43f668e7993a27752b3d62eb8dcd82746f89961e8b42d6f7561e2c",
	"vmw_vsock_virtio_transport_common.ko": "91648c448705a165aea72d4f1a3bd22bb3cb492eb196c7df26069993b1453607",
	"vmw_vsock_virtio_transport.ko":        "a3560764075f301d5edf577223ff9c0c00b9d14ab4b30f7e3f6d7e2d6caa14b9",
}

var diskModules = map[string]string{
	"crc16.ko":          "7197cd29b5f82ccc3d318a945d1cfb9943fa11b766fedfef683a28d71238472d",
	"mbcache.ko":        "c71accfa8faf6a56dc8123f0ca29ae20165dcf6589de30bd86a20caa3c1a0599",
	"jbd2.ko":           "e7a3b140c33f7e4d7b662a22f6734443d51a0a7517268fe6174a9a9553399946",
	"crc32c_generic.ko": "2415214bead87252188fc0b352bf3f5bdd6c41b7dade1d7ce4a8ff00fd21824e",
	"quota_tree.ko":     "bb514de26c1e83953a04d862992c7215ffd87d8aa3d90a9a49f5c7ea08afbecf",
	"quota_v2.ko":       "61221524cc7dfc83c8c9d1cfad22de0877beaa5b2eb2689ffde133945fd7b2f0",
	"ext4.ko":           "8b133b63ab70b2f68063634fff4d5916dd2bba874eb5845a32642878276d1381",
	"virtio_blk.ko":     "186ff9b51253bb4987e92155c2700122ce88e211424dc7aab75d7beb32e30907",
}

func kernelFiles(disk bool) map[string]string {
	files := maps.Clone(inputs)
	if disk {
		maps.Copy(files, diskModules)
	}
	return files
}

// CheckBundle verifies the local build beside the trial executable and
// the external kernel and modules for a disk boot. This grants no lease.
// The launcher must consume a fresh copy checked against the same pin.
func CheckBundle(dir, kernel string) error {
	if err := checkPrograms(dir, "api", guest.ApplicationSHA256); err != nil {
		return err
	}
	return checkKernel(kernel, true)
}

// CheckStatusBundle checks the status program and its blank disk without
// preparing a checkout or starting a VM. Supply a kernel directory to
// verify the external boot inputs as well.
func CheckStatusBundle(dir, kernel string) error {
	if err := checkPrograms(dir, "status", guest.StatusSHA256); err != nil {
		return err
	}
	if _, err := blankTemplate(dir); err != nil {
		return err
	}
	if kernel == "" {
		return nil
	}
	return checkKernel(kernel, true)
}

// CheckJobBundle checks the program of the one-shot job. Its guest has no
// disk, so neither the bundle nor the boot inputs need disk files. Supply a
// kernel directory to verify those inputs as well.
func CheckJobBundle(dir, kernel string) error {
	if err := checkPrograms(dir, "job", guest.JobSHA256); err != nil {
		return err
	}
	if kernel == "" {
		return nil
	}
	return checkKernel(kernel, false)
}

func checkPrograms(dir, name, programPin string) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || len(initPin) != 64 || len(launcherPin) != 64 {
		return errBootFile
	}
	for file, pin := range map[string]string{"init": initPin, name: programPin, "launcher": launcherPin} {
		if _, err := streamPinned(dir, file, pin, io.Discard); err != nil {
			return err
		}
	}
	return nil
}

func checkKernel(kernel string, disk bool) error {
	if !filepath.IsAbs(kernel) || filepath.Clean(kernel) != kernel {
		return errBootFile
	}
	for name, pin := range kernelFiles(disk) {
		if _, err := streamPinned(kernel, name, pin, io.Discard); err != nil {
			return err
		}
	}
	return nil
}

func pinnedFile(dir, name, pin string) ([]byte, error) {
	data, err := boundedFile(filepath.Join(dir, name), false, 64<<20)
	if err != nil || digest(data) != pin {
		return nil, errBootFile
	}
	return data, nil
}

// Stream large boot inputs without keeping a kernel or disk image on
// the heap. The destination is untrusted until the final digest matches.
func streamPinned(dir, name, pin string, dst io.Writer) (int64, error) {
	const limit = 64 << 20
	file, err := openBounded(filepath.Join(dir, name), false, limit)
	if err != nil {
		return 0, errBootFile
	}
	defer file.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(hash, dst), io.LimitReader(file, limit+1))
	if err != nil || n > limit || hex.EncodeToString(hash.Sum(nil)) != pin {
		return 0, errBootFile
	}
	return n, nil
}

// Only stage files in the new private boot directory. A failed copy
// must never be given to cpio or the launcher.
func stageKernel(src, dst, name, pin string) error {
	path := filepath.Join(dst, name)
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = streamPinned(src, name, pin, out)
	if err = errors.Join(err, out.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	return nil
}
