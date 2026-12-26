//go:build enginevm

package apple

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

type statusBoot struct {
	owner [32]byte
	mode  string
	disk  recovery.Disk
}

func (s statusBoot) admits(ctx context.Context, disk, phase string) bool {
	if s.owner == ([32]byte{}) || phase != s.mode {
		return false
	}
	switch phase {
	case "status:create", "status:resume", "status:restore":
		got, err := recovery.InspectDisk(ctx, disk)
		return err == nil && got == s.disk
	}
	return false
}

func (s statusBoot) pack(t *testing.T, dir string) []string {
	t.Helper()
	files := []appFile{{"status", buildStatus(t)}, {"label", []byte("status")}}
	entries, pin := applicationImage(t, dir, files, "/status")
	if pin != guest.StatusPin {
		t.Fatal("unexpected status image")
	}
	// Synthetic build 128. Only the trusted init gets this input.
	data := string(s.owner[:]) + "01011a2b3c4d5e6f0000008000000000" + s.mode
	if err := os.WriteFile(filepath.Join(dir, "status-trial"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return append(entries, "status-trial")
}

func TestGuestBuildStatus(t *testing.T) {
	disk := newDisk(t)
	inspect := func(path string) recovery.Disk {
		t.Helper()
		id, err := recovery.InspectDisk(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	var owner [32]byte
	rand.Read(owner[:])
	run := func(path, phase string, pin recovery.Disk) {
		t.Helper()
		ok := t.Run(phase, func(t *testing.T) {
			boot := statusBoot{owner, "status:" + phase, pin}
			bad := boot
			bad.disk.SHA256[0] ^= 1
			if bad.admits(t.Context(), path, boot.mode) || boot.admits(t.Context(), path, "api:create") {
				t.Fatal("accepted mismatched status boot")
			}
			runBoot(t, false, path, boot.mode, nil, nil, &boot)
		})
		if !ok {
			t.FailNow()
		}
	}
	blank := inspect(disk)
	run(disk, "create", blank)
	saved := inspect(disk)
	if saved == blank {
		t.Fatal("unchanged status disk")
	}
	backup := filepath.Join(filepath.Dir(disk), "backup")
	if err := recovery.CopyDisk(t.Context(), disk, backup, saved); err != nil {
		t.Fatal(err)
	}
	run(disk, "resume", saved)
	original := inspect(disk)
	restored := filepath.Join(filepath.Dir(disk), "restore.img")
	if err := recovery.CopyDisk(t.Context(), backup, restored, saved); err != nil {
		t.Fatal(err)
	}
	run(restored, "restore", saved)
	if inspect(disk) != original || inspect(backup) != saved {
		t.Fatal("restore changed original or backup")
	}
}
