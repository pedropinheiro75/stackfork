//go:build enginevm && enginecli

package apple

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

// savedFiles describes every path under dir. The times also reveal a file
// that was rewritten with the same bytes or created and removed again.
func savedFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		var hash string
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			hash = digest(data)
		}
		st := info.Sys().(*syscall.Stat_t)
		files[path] = fmt.Sprint(st.Dev, st.Ino, st.Mode, st.Nlink, st.Size, st.Mtimespec, st.Ctimespec, hash)
		return nil
	})
	if err != nil {
		t.Fatal("cannot read the saved trial")
	}
	return files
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
	checkRecoveryStop(t)
}

// A lost owner had already armed generation 4. Its receipt must stay usable
// until the stop is saved and never work again after that.
func checkRecoveryStop(t *testing.T) {
	sleep := finalSleep()
	stopped := sleep
	stopped.Generation, stopped.Phase = 4, recovery.Stopped
	hash := digest([]byte("0123456789abcdef0123456789abcdef"))
	fixture := func() (*recovery.Store, string) {
		t.Helper()
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		store, err := recovery.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		r, err := store.Create(sleep.Key)
		for err == nil && r.Generation < sleep.Generation {
			if r, err = store.Update(r, recovery.Starting); err == nil {
				r, err = store.Update(r, recovery.Sleeping)
			}
		}
		if err != nil || r != sleep {
			t.Fatal("cannot reach the final sleep", r, err)
		}
		proof := filepath.Join(dir, "wake-proof")
		if err := os.WriteFile(proof, []byte(hash), 0600); err != nil {
			t.Fatal(err)
		}
		return store, proof
	}
	requireProof := func(proof string) {
		t.Helper()
		if b, err := os.ReadFile(proof); err != nil || string(b) != hash {
			t.Fatal("expected an intact proof", err)
		}
	}
	// A new process reads only what reached the disk.
	requireStopped := func(store *recovery.Store, proof string) {
		t.Helper()
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		store, err := recovery.OpenCommitted(filepath.Dir(proof))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		if _, err := store.Wake(sleep); !errors.Is(err, recovery.ErrStale) {
			t.Fatal("woke a cancelled sleep", err)
		}
		if err := stopRecovery(t.Context(), store, sleep, proof); !errors.Is(err, recovery.ErrStale) {
			t.Fatal("cancelled twice", err)
		}
		if got, err := store.Recover(sleep.Key); err != nil || got != stopped {
			t.Fatal("unexpected stop record", got, err)
		}
	}

	store, proof := fixture()
	requireIntact := func() {
		t.Helper()
		if got, err := store.Load(sleep.Key); err != nil || got != sleep {
			t.Fatal("changed sleeping record", got, err)
		}
		requireProof(proof)
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if err := stopRecovery(ended, store, sleep, proof); !errors.Is(err, context.Canceled) {
		t.Fatal("ignored an ended command", err)
	}
	requireIntact()
	stale := sleep
	stale.Generation--
	if err := stopRecovery(t.Context(), store, stale, proof); !errors.Is(err, recovery.ErrStale) {
		t.Fatal("accepted stale stop", err)
	}
	requireIntact()
	pending := filepath.Join(filepath.Dir(proof), "pending")
	if err := os.Mkdir(pending, 0700); err != nil {
		t.Fatal(err)
	}
	if err := stopRecovery(t.Context(), store, sleep, proof); !errors.Is(err, os.ErrExist) {
		t.Fatal("lost save error", err)
	}
	requireIntact()
	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}
	if err := stopRecovery(t.Context(), store, sleep, proof); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(proof); !os.IsNotExist(err) {
		t.Fatal("cancelled proof still exists", err)
	}
	requireStopped(store, proof)

	// The user immutable flag blocks only the removal. The journal can
	// still save the stop, so the complete proof must be worthless.
	store, proof = fixture()
	const immutable = 0x2 // UF_IMMUTABLE
	if err := syscall.Chflags(proof, immutable); err != nil {
		t.Fatal(err)
	}
	defer syscall.Chflags(proof, 0)
	if err := stopRecovery(t.Context(), store, sleep, proof); !errors.Is(err, os.ErrPermission) {
		t.Fatal("lost removal error", err)
	}
	requireProof(proof)
	requireStopped(store, proof)
	requireProof(proof)
}
