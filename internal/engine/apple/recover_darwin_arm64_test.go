//go:build enginevm && enginecli

package apple

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

func flipByte(t *testing.T, path string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	_, err = file.ReadAt(b[:], 0)
	if err == nil {
		b[0] ^= 1
		_, err = file.WriteAt(b[:], 0)
	}
	if closeErr := file.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
}

func loseSleepingOwner(t *testing.T, cmd *exec.Cmd, disk string, port int, saved recovery.Disk, code string, refuse func(string)) {
	t.Helper()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if cmd.Wait() == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatal("owner survived")
	}
	if got, err := recovery.InspectDisk(t.Context(), disk); err != nil || got != saved || ports.Listening(port) {
		t.Fatal("disk or listener after owner loss", err)
	}
	refuse("invalid")
	refuse(fmt.Sprintf("%064x", 1))
	proof := filepath.Join(filepath.Dir(disk), "wake-proof")
	if err := os.Rename(proof, proof+".saved"); err != nil {
		t.Fatal(err)
	}
	refuse(code)
	if err := os.Rename(proof+".saved", proof); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(filepath.Dir(disk), "pending")
	if err := os.WriteFile(pending, []byte("incomplete"), 0600); err != nil {
		t.Fatal(err)
	}
	refuse(code)
	if err := os.Remove(pending); err != nil {
		t.Fatal("discarded pending transition", err)
	}
	link := disk + ".link"
	if err := os.Link(disk, link); err != nil {
		t.Fatal(err)
	}
	refuse(code)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	flipByte(t, disk)
	refuse(code)
	flipByte(t, disk)
}

func checkReceipt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "volume.img")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(32 << 20); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	disk := cycleDisk{file: file, path: path, expected: recovery.Disk{Size: 32 << 20, SHA256: [32]byte{1}}}
	hash := digest([]byte("0123456789abcdef0123456789abcdef"))
	manifest := digest([]byte("prepared"))
	code, err := receipt(dir, manifest, &disk, hash)
	if err != nil {
		t.Fatal(err)
	}
	other := func(parent, identity string, d cycleDisk, value string) {
		t.Helper()
		if got, err := receipt(parent, identity, &d, value); err != nil || got == code {
			t.Fatal("expected distinct receipt", err)
		}
	}
	other(t.TempDir(), manifest, disk, hash)
	other(dir, digest([]byte("foreign")), disk, hash)
	other(dir, manifest, disk, digest(nil))
	changed := disk
	changed.expected.SHA256[0]++
	other(dir, manifest, changed, hash)
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := recovery.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	prior, err := store.Create(finalSleep().Key)
	if err != nil {
		t.Fatal(err)
	}
	o := probeOwner{disk: &disk, store: store, out: io.Discard}
	for gen := uint64(2); gen <= 3; gen++ {
		prior, err = store.Update(prior, recovery.Starting)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := o.issueReceipt(dir, manifest, prior, "0123456789abcdef0123456789abcdef"); err == nil {
			t.Fatal("issued for starting launch")
		}
		prior, err = store.Update(prior, recovery.Sleeping)
		if err != nil {
			t.Fatal(err)
		}
		if gen == 2 {
			if _, err := o.issueReceipt(dir, manifest, prior, "0123456789abcdef0123456789abcdef"); err == nil {
				t.Fatal("issued on first sleep")
			}
		}
	}
	revoke, err := o.issueReceipt(dir, manifest, prior, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := revoke(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := o.issueReceipt(dir, manifest, prior, "0123456789abcdef0123456789abcdef"); err == nil {
		t.Fatal("overwrote verifier")
	}
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(path, 32<<20); err != nil {
		t.Fatal(err)
	}
	if _, err := receipt(dir, manifest, &disk, hash); err == nil {
		t.Fatal("accepted replacement inode")
	}
	disk.file, err = os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	other(dir, manifest, disk, hash)
	r := probeReads{previousHash: hash}
	const body = "api:fresh:0123456789abcdef0123456789abcdef"
	if !r.matches([]byte(body), "api:fresh") || r.matches([]byte(body), "api:old") || r.matches([]byte(body[:len(body)-1]+"0"), "api:fresh") {
		t.Fatal("wrong recovery response binding")
	}
}
