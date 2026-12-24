package dashboard

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/dockerdisk"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// A full disk is re-measured every 30 s, so the banner clears soon after space is freed.
func TestFullDiskIsMeasuredMoreOften(t *testing.T) {
	var d diskState
	if d.ttl() != diskTTL {
		t.Fatal("no reading yet: normal interval")
	}
	d.usage = &dockerdisk.Usage{Percent: 99}
	if d.ttl() != fullDiskTTL {
		t.Fatal("a full disk must be re-measured sooner")
	}
	d.usage = &dockerdisk.Usage{Percent: 40}
	if d.ttl() != diskTTL {
		t.Fatal("a healthy disk keeps the normal interval")
	}
}

// The legacy checkout is the only sleeper. The header should reuse even a
// stale reading without running the measurement container or renewing its TTL.
func TestSleepingDiskBanner(t *testing.T) {
	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\necho 'overlay 100 20 80 20% /'\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	base, legacy := t.TempDir(), t.TempDir()
	s, err := New(base, legacy, "test", 55512)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dir := filepath.Join(legacy, "idv-sleep")
	for _, path := range []string{dir, filepath.Join(base, "proxy")} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := state.WritePrivate(filepath.Join(base, "proxy", "host.json"), struct{}{}); err != nil {
		t.Fatal(err)
	}
	m := state.Manifest{Project: "idv-sleep", Root: t.TempDir(), Branch: "main", WantRunning: true}
	if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), m); err != nil {
		t.Fatal(err)
	}
	idle := state.Idle{Minutes: 1, Containers: []string{"id"}}
	if err := idle.Save(dir); err != nil {
		t.Fatal(err)
	}
	s.disk.usage = &dockerdisk.Usage{Percent: 90}
	read := func() int {
		t.Helper()
		rec := httptest.NewRecorder()
		s.handleDisk(rec, httptest.NewRequest("GET", "/api/disk", nil))
		var body struct{ Percent int }
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Percent
	}
	if read() != 90 {
		t.Fatal("missing cached disk measurement")
	}
	s.disk.mu.Lock()
	refreshed := s.disk.measuring || !s.disk.at.IsZero()
	s.disk.mu.Unlock()
	if refreshed {
		t.Fatal("started disk measurement during sleep")
	}
	if err := idle.Awake(dir); err != nil {
		t.Fatal(err)
	}
	read()
	deadline := time.Now().Add(5 * time.Second)
	for read() != 20 {
		if time.Now().After(deadline) {
			t.Fatal("did not refresh disk measurement after wake")
		}
		time.Sleep(time.Millisecond)
	}
}
