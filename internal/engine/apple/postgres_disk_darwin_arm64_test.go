//go:build enginevm

package apple

import (
	"context"
	"crypto/rand"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Rebuild the ramdisk from scratch for each boot. Only the ext4 image
// carries the two ownership records and the kernel quota settings across.
func TestPostgresDisk(t *testing.T) {
	if os.Getenv("STACKFORK_VM_MKE2FS") == "" {
		t.Skip("set STACKFORK_VM_MKE2FS to the absolute path to mke2fs")
	}
	image := formatDisk(t, "16384", "131072")
	dir := filepath.Dir(image)
	launcher := buildGuest(t, dir)
	modules := copyKernel(t, bootInputs(t), dir, true)
	var owner [32]byte
	rand.Read(owner[:])
	for _, phase := range []string{"postgres-create", "postgres-foreign", "postgres-reopen"} {
		id := owner
		if phase == "postgres-foreign" {
			id[0] ^= 1
		}
		if err := os.WriteFile(filepath.Join(dir, "postgres-id"), id[:], 0600); err != nil {
			t.Fatal(err)
		}
		t.Log(phase)
		var key [32]byte
		rand.Read(key[:])
		if err := os.WriteFile(filepath.Join(dir, "boot-key"), key[:], 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "phase"), []byte(phase), 0600); err != nil {
			t.Fatal(err)
		}
		ramdisk := packRamdisk(t, dir, append(modules, "init", "boot-key", "phase", "postgres-id"))
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		cmd := exec.CommandContext(ctx, launcher, "volume", "postgres-volume", phase)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir}
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("%s: %v: %s", phase, err, out)
		}
		if err := os.Remove(ramdisk); err != nil {
			t.Fatal(err)
		}
	}
}
