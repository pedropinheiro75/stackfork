//go:build enginevm

package apple

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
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
	boot := func(phase string) string {
		t.Helper()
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
		return string(out)
	}
	boot("postgres-create")
	writer := boot("postgres-reopen")
	row, ok := strings.CutPrefix(writer, "PG_ROW write ")
	if !ok || !validRowDigest(row) {
		t.Fatalf("invalid session write receipt %q", writer)
	}

	// The disk is detached. Keep both expected digests on the host.
	inspect := func(name string) recovery.Disk {
		t.Helper()
		disk, err := recovery.InspectDisk(t.Context(), name)
		if err != nil || disk.Size != 512<<20 {
			t.Fatal("invalid stopped disk", disk.Size, err)
		}
		return disk
	}
	saved := inspect(image)
	copyDisk := func(src, dst string) {
		t.Helper()
		var fs syscall.Statfs_t
		if err := syscall.Statfs(dir, &fs); err != nil {
			t.Fatal(err)
		}
		// Leave another image's worth of room for the test and its ramdisk.
		if fs.Bsize == 0 || fs.Bavail <= uint64(2*saved.Size)/uint64(fs.Bsize) {
			t.Fatal("insufficient free space for a PostgreSQL disk copy")
		}
		if err := recovery.CopyDisk(t.Context(), src, dst, saved); err != nil {
			t.Fatal(err)
		}
		if inspect(dst) != saved {
			t.Fatal("copied disk changed")
		}
	}
	backup := filepath.Join(dir, "backup.img")
	copyDisk(image, backup)
	boot("postgres-foreign")

	// Never infer the operation from the contents of the volume. Both
	// readers must fail if the simulated row is absent.
	reader := exec.Command("go", "build", "-trimpath", "-ldflags", "-X main.sessionAction=read",
		"-o", filepath.Join(dir, "init"), "./testdata/init")
	reader.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	if out, err := reader.CombinedOutput(); err != nil {
		t.Fatalf("build session reader: %v: %s", err, out)
	}
	read := func(which string) {
		t.Helper()
		if got := boot("postgres-reopen"); got != "PG_ROW read "+row {
			t.Fatalf("%s: unexpected session row %q", which, got)
		}
		t.Log(which, "row matched and removed")
	}
	read("original")
	retired := filepath.Join(dir, "retired.img")
	if err := os.Rename(image, retired); err != nil {
		t.Fatal(err)
	}
	after := inspect(retired)
	if after == saved {
		t.Fatal("original disk did not change")
	}
	copyDisk(backup, image)
	read("restored")
	if inspect(backup) != saved || inspect(retired) != after {
		t.Fatal("restore changed the backup or the retired disk")
	}
}

func validRowDigest(row string) bool {
	if len(row) != 65 || row[64] != '\n' {
		return false
	}
	b, err := hex.DecodeString(row[:64])
	return err == nil && [32]byte(b) != [32]byte{} && hex.EncodeToString(b) == row[:64]
}

func TestPostgresRowDigest(t *testing.T) {
	row := strings.Repeat("ab", 32)
	if !validRowDigest(row + "\n") {
		t.Fatal("rejected a complete receipt")
	}
	for _, bad := range []string{
		row, row[:62] + "\n", row + "\n" + row + "\n", strings.ToUpper(row) + "\n",
		strings.Repeat("0", 64) + "\n", "xx" + row[2:] + "\n",
	} {
		if validRowDigest(bad) {
			t.Fatalf("accepted %q", bad)
		}
	}
}
