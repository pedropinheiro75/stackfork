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
	"strconv"
	"syscall"
	"time"
)

const probeCommand = "stackfork-guest"

var errProbeBundle = errors.New("invalid guest probe bundle")

// GuestTrial selects a fixed operation of the trusted local helper.
type GuestTrial uint8

const (
	ProbeTrial GuestTrial = iota + 1
	IdleTrial
	IdleReadURLTrial
	RecoverableTrial
	RecoverableIdleReadURLTrial
	RecoveryTrial
	VerifyRecoveryTrial
	CancelRecoveryTrial
	HandoffTrial
	RecoverableHandoffTrial
	ReadURLTrial
	RecoverableReadURLTrial
	VerifyCheckpointTrial
	ResumeCheckpointTrial
	CancelCheckpointTrial
)

type trialCommand struct {
	args     []string
	limit    time.Duration
	template bool
	stdin    *os.File
}

func (trial GuestTrial) command(checkpointAfter uint32) (trialCommand, error) {
	if checkpointAfter != 0 && (trial != ReadURLTrial && trial != IdleReadURLTrial || checkpointAfter < 2) {
		return trialCommand{}, errProbeBundle
	}
	// Leave ten seconds beyond each owner's deadline.
	switch trial {
	case ProbeTrial:
		return trialCommand{args: []string{"probe"}, limit: 30 * time.Second}, nil
	case IdleTrial, IdleReadURLTrial, RecoverableTrial, RecoverableIdleReadURLTrial:
		args := []string{"repeat", "-auto-idle"}
		switch trial {
		case IdleReadURLTrial:
			args = append(args, "-read-url")
		case RecoverableTrial:
			args = append(args, "-recoverable")
		case RecoverableIdleReadURLTrial:
			args = append(args, "-read-url", "-recoverable")
		}
		if checkpointAfter != 0 {
			args = append(args, "-checkpoint-after", strconv.FormatUint(uint64(checkpointAfter), 10))
		}
		return trialCommand{args: args, limit: 80 * time.Second, template: true}, nil
	case HandoffTrial, RecoverableHandoffTrial, ReadURLTrial, RecoverableReadURLTrial:
		// The helper validates the input against the prepared project
		// and port before creating a disk for the supplied value.
		op := trialCommand{args: []string{"handoff"}, limit: 150 * time.Second, template: true, stdin: os.Stdin}
		if trial == ReadURLTrial || trial == RecoverableReadURLTrial {
			op.args = append(op.args, "-read-url")
		}
		if trial == RecoverableHandoffTrial || trial == RecoverableReadURLTrial {
			op.args = append(op.args, "-recoverable")
		}
		if checkpointAfter != 0 {
			op.args = append(op.args, "-checkpoint-after", strconv.FormatUint(uint64(checkpointAfter), 10))
		}
		if trial != HandoffTrial {
			op.limit = 175 * time.Second
		}
		return op, nil
	case RecoveryTrial, VerifyRecoveryTrial, CancelRecoveryTrial, VerifyCheckpointTrial, ResumeCheckpointTrial, CancelCheckpointTrial:
		// These operations check a receipt against an existing disk.
		command := "recover"
		switch trial {
		case VerifyRecoveryTrial:
			command = "verify-recovery"
		case CancelRecoveryTrial:
			// A separate verb makes an older helper refuse it.
			command = "cancel-recovery"
		case VerifyCheckpointTrial:
			command = "verify-checkpoint"
		case ResumeCheckpointTrial:
			command = "resume"
		case CancelCheckpointTrial:
			command = "cancel-checkpoint"
		}
		return trialCommand{args: []string{command}, limit: 150 * time.Second, stdin: os.Stdin}, nil
	default:
		return trialCommand{}, errProbeBundle
	}
}

// RunGuestProbe starts, checks, recovers or cancels a sample API trial. The
// caller supplies the digest from a trusted build, independently of the
// checkout and state.
// The child rechecks the preparation, boot files and port under its own
// launch policy. It owns the VM, journal and shutdown.
func RunGuestProbe(ctx context.Context, root, base, bundle string, pin [32]byte, inputs string, trial GuestTrial, checkpointAfter uint32, out io.Writer) (result error) {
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
	op, err := trial.command(checkpointAfter)
	if err != nil {
		return err
	}
	if op.template {
		// The owner verifies the template against its embedded digest
		// before reserving the port or creating a private disk.
		if err := copyProbeFile(bundle, dir, "blank.img", pin); err != nil {
			return err
		}
	}
	if err := p.current(root, base); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, op.limit)
	defer cancel()
	args := append(op.args, "-boot-inputs", inputs, root, base)
	cmd := exec.CommandContext(ctx, filepath.Join(dir, probeCommand), args...)
	cmd.Dir, cmd.Env, cmd.Stdout = dir, []string{}, out
	if op.stdin != nil {
		cmd.Stdin = op.stdin
	}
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

func stageProbe(bundle, dir string, pin [32]byte) error {
	return stageBundle(bundle, dir, "api", pin)
}

// Never execute the source path after checking it. Only the verified
// private copy gets execute permission. The owner reads its three pinned
// boot files beside its own executable. The program names the workload.
func stageBundle(bundle, dir, program string, pin [32]byte) error {
	if err := checkBundleDir(bundle); err != nil {
		return err
	}
	for _, name := range []string{probeCommand, "init", "launcher", program} {
		if err := copyProbeFile(bundle, dir, name, pin); err != nil {
			return err
		}
	}
	path := filepath.Join(dir, probeCommand)
	file, err := os.Open(path)
	if err != nil {
		return errProbeBundle
	}
	defer file.Close()
	if err := checkProbeBuild(file); err != nil {
		return err
	}
	return os.Chmod(path, 0500)
}

func checkBundleDir(bundle string) error {
	info, err := os.Lstat(bundle)
	if err != nil || info.Mode() != os.ModeDir|0700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errProbeBundle
	}
	return nil
}

// checkProbeBuild requires the helper program with its tag for this platform.
func checkProbeBuild(helper io.ReaderAt) error {
	build, err := buildinfo.Read(helper)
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
	return nil
}

const probeFileLimit = 64 << 20

// openProbeFile opens one checked source file of a bundle.
func openProbeFile(bundle, name string) (*os.File, int64, error) {
	src, err := openBounded(filepath.Join(bundle, name), false, probeFileLimit)
	if err != nil {
		return nil, 0, errProbeBundle
	}
	return checkProbeFile(src, name)
}

// checkProbeFile takes over an open source file and returns its expected size.
// The file can grow after openBounded, so this size must be within the limit too.
func checkProbeFile(src *os.File, name string) (*os.File, int64, error) {
	info, err := src.Stat()
	valid := err == nil && info.Size() <= probeFileLimit && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
	if name == "blank.img" {
		valid = valid && info.Mode() == 0600 && info.Size() == 32<<20
	} else {
		valid = valid && info.Mode() == 0700
	}
	if !valid {
		src.Close()
		return nil, 0, errProbeBundle
	}
	return src, info.Size(), nil
}

func copyProbeFile(bundle, dir, name string, pin [32]byte) error {
	src, size, err := openProbeFile(bundle, name)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, probeFileLimit+1))
	if err = errors.Join(err, dst.Close()); err != nil || n != size || n == 0 ||
		(name == probeCommand && [32]byte(h.Sum(nil)) != pin) {
		return errProbeBundle
	}
	return nil
}
