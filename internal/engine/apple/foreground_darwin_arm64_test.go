package apple

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestGuestProbeStaging(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(tmp, "bundle")
	if err := os.Mkdir(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(bundle, probeCommand)
	data := []byte("not a trial binary")
	pin := sha256.Sum256(data)
	for _, name := range []string{probeCommand, "api", "launcher", "init"} {
		if err := os.WriteFile(filepath.Join(bundle, name), data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	stage := func() string {
		dir, err := os.MkdirTemp(tmp, "stage")
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	root, base := stage(), stage()
	if !outsidePreparation(bundle, root, base) || outsidePreparation(bundle, tmp, base) || outsidePreparation(bundle, root, tmp) || outsidePreparation(bundle, root, bundle) {
		t.Fatal("bundle must be outside the checkout and state")
	}
	dir := stage()
	if err := copyProbeFile(bundle, dir, probeCommand, pin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("changed"), 0700); err != nil {
		t.Fatal(err)
	}
	staged := filepath.Join(dir, probeCommand)
	if b, err := os.ReadFile(staged); err != nil || string(b) != string(data) {
		t.Fatal("source changed the copy")
	}
	if err := copyProbeFile(bundle, stage(), probeCommand, pin); err == nil {
		t.Fatal("changed helper accepted")
	}
	if err := os.WriteFile(file, data, 0700); err != nil {
		t.Fatal(err)
	}
	refuse := func(src string, copied bool) {
		t.Helper()
		dst := stage()
		if err := stageProbe(src, dst, pin); err == nil {
			t.Fatal("accepted invalid bundle")
		}
		if st, err := os.Stat(filepath.Join(dst, probeCommand)); (err == nil) != copied || err == nil && st.Mode()&0111 != 0 {
			t.Fatal("enabled execution before validation")
		}
	}
	refuse(bundle, true)
	if err := os.Chmod(bundle, 0755); err != nil {
		t.Fatal(err)
	}
	refuse(bundle, false)
	if err := os.Chmod(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(tmp, "link")
	if err := os.Symlink(bundle, alias); err != nil {
		t.Fatal(err)
	}
	if err := copyProbeFile(alias, stage(), probeCommand, pin); err == nil {
		t.Fatal("linked source accepted")
	}
	if err := os.Chmod(file, 0755); err != nil {
		t.Fatal(err)
	}
	if err := copyProbeFile(bundle, stage(), probeCommand, pin); err == nil {
		t.Fatal("public file accepted")
	}
	if err := os.Truncate(filepath.Join(bundle, "api"), 64<<20+1); err != nil {
		t.Fatal(err)
	}
	if err := copyProbeFile(bundle, stage(), "api", pin); err == nil {
		t.Fatal("oversized boot file accepted")
	}
}

func TestGuestIdleTemplate(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(tmp, "blank.img")
	if err := os.WriteFile(file, []byte("short"), 0600); err != nil {
		t.Fatal(err)
	}
	stage := func(want bool) {
		t.Helper()
		dir, err := os.MkdirTemp(tmp, "copy")
		if err != nil {
			t.Fatal(err)
		}
		err = copyProbeFile(tmp, dir, "blank.img", [32]byte{})
		if (err == nil) != want {
			t.Fatalf("template acceptance: %v", err)
		}
		info, err := os.Stat(filepath.Join(dir, "blank.img"))
		if !want {
			if !os.IsNotExist(err) {
				t.Fatal("left a rejected template")
			}
			return
		}
		if err != nil || info.Size() != 32<<20 || info.Mode() != 0600 {
			t.Fatal("wrong private copy")
		}
	}
	stage(false)
	if err := os.Truncate(file, 32<<20); err != nil {
		t.Fatal(err)
	}
	stage(true)
	if err := os.Chmod(file, 0700); err != nil {
		t.Fatal(err)
	}
	stage(false)
	if err := os.Chmod(file, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(file, 32<<20+1); err != nil {
		t.Fatal(err)
	}
	stage(false)
}

func TestGuestRecoveryCommands(t *testing.T) {
	for _, tc := range []struct {
		mode     GuestTrial
		args     []string
		seconds  time.Duration
		template bool
		stdin    *os.File
	}{
		{ProbeTrial, []string{"probe"}, 30, false, nil},
		{IdleTrial, []string{"repeat", "-auto-idle"}, 80, true, nil},
		{IdleReadURLTrial, []string{"repeat", "-auto-idle", "-read-url"}, 80, true, nil},
		{RecoverableTrial, []string{"repeat", "-auto-idle", "-recoverable"}, 80, true, nil},
		{RecoverableIdleReadURLTrial, []string{"repeat", "-auto-idle", "-read-url", "-recoverable"}, 80, true, nil},
		{HandoffTrial, []string{"handoff"}, 150, true, os.Stdin},
		{ReadURLTrial, []string{"handoff", "-read-url"}, 175, true, os.Stdin},
		{RecoverableHandoffTrial, []string{"handoff", "-recoverable"}, 175, true, os.Stdin},
		{RecoverableReadURLTrial, []string{"handoff", "-read-url", "-recoverable"}, 175, true, os.Stdin},
		{RecoveryTrial, []string{"recover"}, 150, false, os.Stdin},
		{VerifyRecoveryTrial, []string{"verify-recovery"}, 150, false, os.Stdin},
		{CancelRecoveryTrial, []string{"cancel-recovery"}, 150, false, os.Stdin},
		{VerifyCheckpointTrial, []string{"verify-checkpoint"}, 150, false, os.Stdin},
		{ResumeCheckpointTrial, []string{"resume"}, 150, false, os.Stdin},
		{CancelCheckpointTrial, []string{"cancel-checkpoint"}, 150, false, os.Stdin},
	} {
		op, err := tc.mode.command(0)
		if err != nil || !slices.Equal(op.args, tc.args) || op.limit != tc.seconds*time.Second ||
			op.template != tc.template || op.stdin != tc.stdin {
			t.Fatalf("unexpected command for trial %d", tc.mode)
		}
		if tc.mode != ReadURLTrial && tc.mode != IdleReadURLTrial {
			if _, err := tc.mode.command(2); err == nil {
				t.Fatalf("trial %d accepted a checkpoint count", tc.mode)
			}
		}
	}
	if _, err := GuestTrial(0).command(0); err == nil {
		t.Fatal("missing trial selection accepted")
	}
}

func TestGuestCheckpointCommand(t *testing.T) {
	for _, tc := range []struct {
		mode    GuestTrial
		args    []string
		seconds time.Duration
		stdin   *os.File
	}{
		{ReadURLTrial, []string{"handoff", "-read-url", "-checkpoint-after"}, 175, os.Stdin},
		{IdleReadURLTrial, []string{"repeat", "-auto-idle", "-read-url", "-checkpoint-after"}, 80, nil},
	} {
		if _, err := tc.mode.command(1); err == nil {
			t.Fatalf("trial %d accepted a single session", tc.mode)
		}
		for after, count := range map[uint32]string{2: "2", 3: "3", 4294967295: "4294967295"} {
			op, err := tc.mode.command(after)
			if err != nil || !slices.Equal(op.args, append(slices.Clone(tc.args), count)) ||
				op.limit != tc.seconds*time.Second || !op.template || op.stdin != tc.stdin {
				t.Fatalf("unexpected checkpoint command for trial %d after %s", tc.mode, count)
			}
		}
	}
}
