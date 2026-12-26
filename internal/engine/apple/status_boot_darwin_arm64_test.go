//go:build enginevm

package apple

import (
	"context"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// statusBoot pins the reusable session to one stopped disk.
type statusBoot struct {
	statusSession
	disk recovery.Disk
}

func (s *statusBoot) admits(ctx context.Context, disk, phase string) bool {
	if s == nil {
		return phase != "status" && !strings.HasPrefix(phase, "status:")
	}
	if _, err := s.encode(); err != nil || phase != s.phase {
		return false
	}
	got, err := recovery.InspectDisk(ctx, disk)
	return err == nil && got == s.disk
}

func (s statusBoot) pack(t *testing.T, dir string, key relay.Key) []string {
	t.Helper()
	files := []appFile{{"status", buildStatus(t)}, {"label", []byte("status")}}
	entries, pin := applicationImage(t, dir, files, "/status")
	if pin != guest.StatusPin {
		t.Fatal("unexpected status image")
	}
	data, err := s.payload(key)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(data)
	if err := os.WriteFile(filepath.Join(dir, "status-trial"), data, 0600); err != nil {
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
	// Synthetic build. Every boot gets the same claim from the caller.
	record := buildstatus.Record{Revision: "1a2b3c4d5e6f", Build: 128, Result: "passed"}
	run := func(path, phase string, pin recovery.Disk) {
		t.Helper()
		ok := t.Run(phase, func(t *testing.T) {
			session, err := newStatusSession("status:"+phase, owner, record)
			if err != nil {
				t.Fatal(err)
			}
			boot := statusBoot{session, pin}
			bad := boot
			bad.disk.SHA256[0] ^= 1
			if bad.admits(t.Context(), path, boot.phase) || boot.admits(t.Context(), path, "api:create") {
				t.Fatal("accepted mismatched status boot")
			}
			runBoot(t, false, path, boot.phase, nil, nil, &boot)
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
