package apple

import (
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

const probeCommand = "stackfork-guest"

var errProbeBundle = errors.New("invalid guest probe bundle")

// RunGuestProbe starts the diskless or two-wake trial. The caller supplies the
// digest from a trusted build, independently of the checkout and state.
// The child rechecks the preparation, boot files and port under its own
// launch policy. It owns the VM, journal and shutdown.
func RunGuestProbe(ctx context.Context, root, base, bundle string, pin [32]byte, inputs string, idle bool, out io.Writer) (result error) {
	p, err := readPrepared(root, base)
	if err != nil || !filepath.IsAbs(inputs) || filepath.Clean(inputs) != inputs || !outsidePreparation(bundle, root, base) {
		return errProbeBundle
	}
	dir, err := os.MkdirTemp("/private/tmp", "sf-probe-")
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, os.RemoveAll(dir)) }()
	if err := stageProbe(bundle, dir, pin); err != nil {
		return err
	}
	args, limit := []string{"probe"}, 30*time.Second
	if idle {
		// The owner verifies the template against its embedded digest
		// before reserving the port or creating a private disk.
		if err := copyProbeFile(bundle, dir, "blank.img", pin); err != nil {
			return err
		}
		args, limit = []string{"repeat", "-auto-idle"}, 80*time.Second
	}
	if err := p.current(root, base); err != nil {
		return err
	}

	// Leave ten seconds beyond the owner's 20 or 70 second deadline.
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	args = append(args, "-boot-inputs", inputs, root, base)
	cmd := exec.CommandContext(ctx, filepath.Join(dir, probeCommand), args...)
	cmd.Dir, cmd.Env, cmd.Stdout = dir, []string{}, out
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 8 * time.Second
	return cmd.Run()
}

// Compare directory identities as the volume may ignore case.
func outsidePreparation(bundle, root, base string) bool {
	if !filepath.IsAbs(bundle) || filepath.Clean(bundle) != bundle {
		return false
	}
	checkout, err := os.Stat(root)
	if err != nil {
		return false
	}
	state, err := os.Stat(base)
	if err != nil {
		return false
	}
	for dir := bundle; ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || os.SameFile(info, checkout) || os.SameFile(info, state) {
			return false
		}
		if filepath.Dir(dir) == dir {
			return true
		}
	}
}

// Never execute the source path after checking it. Only the verified
// private copy gets execute permission. The owner reads its three pinned
// boot files beside its own executable.
func stageProbe(bundle, dir string, pin [32]byte) error {
	info, err := os.Lstat(bundle)
	if err != nil || info.Mode() != os.ModeDir|0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errProbeBundle
	}
	for _, name := range []string{probeCommand, "init", "launcher", "api"} {
		if err := copyProbeFile(bundle, dir, name, pin); err != nil {
			return err
		}
	}
	path := filepath.Join(dir, probeCommand)
	build, err := buildinfo.ReadFile(path)
	if err != nil || build.Path != "github.com/pedropinheiro75/stackfork/cmd/stackfork-guest" {
		return errProbeBundle
	}
	settings := make(map[string]string)
	for _, setting := range build.Settings {
		settings[setting.Key] = setting.Value
	}
	if settings["GOOS"] != "darwin" || settings["GOARCH"] != "arm64" ||
		settings["CGO_ENABLED"] != "0" || settings["-tags"] != "enginevm" {
		return errProbeBundle
	}
	return os.Chmod(path, 0500)
}

func copyProbeFile(bundle, dir, name string, pin [32]byte) error {
	const limit = 64 << 20
	src, err := openBounded(filepath.Join(bundle, name), false, limit)
	if err != nil {
		return errProbeBundle
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errProbeBundle
	}
	if name == "blank.img" {
		if info.Mode() != 0600 || info.Size() != 32<<20 {
			return errProbeBundle
		}
	} else if info.Mode() != 0700 {
		return errProbeBundle
	}
	dst, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, limit+1))
	if err = errors.Join(err, dst.Close()); err != nil || n != info.Size() || n == 0 ||
		(name == probeCommand && [32]byte(h.Sum(nil)) != pin) {
		return errProbeBundle
	}
	return nil
}
