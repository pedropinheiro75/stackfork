//go:build enginevm

package apple

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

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

// TestGuestVolumeRecovery only ever formats a newly created regular file.
// Each boot has a fresh initrd, key, VM and launcher. Only the disk persists.
func TestGuestVolumeRecovery(t *testing.T) {
	if os.Getenv("STACKFORK_VM_MKE2FS") == "" {
		t.Skip("set STACKFORK_VM_MKE2FS to the absolute path to mke2fs")
	}
	runVolumeRecovery(t, newDisk(t))
}

func newDisk(t *testing.T) string {
	t.Helper()
	tool := os.Getenv("STACKFORK_VM_MKE2FS")
	if !filepath.IsAbs(tool) {
		t.Fatal("expected an absolute mke2fs path")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(dir, "volume.img")
	f, err := os.OpenFile(disk, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "mke2fs.conf")
	if err := os.WriteFile(config, []byte("[fs_types]\n ext4 = {\n features = has_journal,extent,filetype,quota\n }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, "-q", "-t", "ext4", "-b", "4096", "-N", "256", "-E", "lazy_itable_init=0,lazy_journal_init=0", "volume.img", "8192")
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin", "MKE2FS_CONFIG=" + config}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("format test image: %v: %s", err, out)
	}
	return disk
}

func runVolumeRecovery(t *testing.T, disk string) {
	dir := filepath.Dir(disk)
	run := func(path, phase string) {
		t.Helper()
		t.Log(phase)
		boot(t, false, path, phase)
	}
	run(disk, "interrupt")
	run(disk, "recover")

	// The launcher has exited and the guest unmounted the disk. Keep
	// the identity outside the backup and let the source move ahead.
	inspect := func(path string) recovery.Disk {
		t.Helper()
		id, err := recovery.InspectDisk(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	pin := inspect(disk)
	backup := filepath.Join(dir, "snapshot")
	if err := recovery.CopyDisk(t.Context(), disk, backup, pin); err != nil {
		t.Fatal(err)
	}
	run(disk, "verify")
	advanced := inspect(disk)
	if advanced == pin {
		t.Fatal("source disk did not advance")
	}

	restored := filepath.Join(dir, "restored.img")
	if err := recovery.CopyDisk(t.Context(), backup, restored, pin); err != nil {
		t.Fatal(err)
	}
	if inspect(restored) != pin {
		t.Fatal("restored bytes differ")
	}
	run(restored, "restore")
	if inspect(backup) != pin || inspect(disk) != advanced {
		t.Fatal("booting the restored disk changed the source or backup")
	}
}

// The recovery guest has unmounted its disk and the launcher has exited.
func restoreCheckout(t *testing.T, disk string) (string, func()) {
	t.Helper()
	pin, err := recovery.InspectDisk(t.Context(), disk)
	if err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(filepath.Dir(disk), "backup")
	restored := filepath.Join(filepath.Dir(disk), "restored.img")
	if err := recovery.CopyDisk(t.Context(), disk, backup, pin); err != nil {
		t.Fatal(err)
	}
	if err := recovery.CopyDisk(t.Context(), backup, restored, pin); err != nil {
		t.Fatal(err)
	}
	if got, err := recovery.InspectDisk(t.Context(), restored); err != nil || got != pin {
		t.Fatal("restored checkout disk changed", err)
	}
	return restored, func() {
		t.Helper()
		for _, path := range []string{disk, backup} {
			if got, err := recovery.InspectDisk(t.Context(), path); err != nil || got != pin {
				t.Fatal("restored checkout changed the original disk or backup", err)
			}
		}
	}
}
