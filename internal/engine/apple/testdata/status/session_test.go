//go:build darwin || linux

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

const (
	record = "01011a2b3c4d5e6f0000008000000000"
	nonce  = "0123456789abcdef0123456789abcdef"
)

func volume(t *testing.T) buildstatus.Store {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	return buildstatus.Store{Dir: dir, UID: st.Uid, GID: st.Gid}
}

func pipePair(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	for _, f := range []*os.File{r, w} {
		if err := f.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	return r, w
}

func send(t *testing.T, w *os.File, request string) {
	t.Helper()
	if _, err := io.WriteString(w, request); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func expect(t *testing.T, r *os.File, want string) {
	t.Helper()
	got, err := io.ReadAll(r)
	if err != nil || string(got) != want {
		t.Fatalf("got %d bytes, want %d: %v", len(got), len(want), err)
	}
}

type client struct {
	ready              *os.File
	write, read, probe exchange
}

func launch(t *testing.T, s buildstatus.Store, mode string) client {
	t.Helper()
	ready, signal := pipePair(t)
	var ends [3]exchange
	var peer [3]exchange
	for i := range ends {
		ends[i].input, peer[i].output = pipePair(t)
		peer[i].input, ends[i].output = pipePair(t)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		serve(mode, s, signal, ends[0], ends[1], ends[2])
	}()
	t.Cleanup(func() {
		for _, p := range peer {
			p.close()
		}
		<-done
	})
	return client{ready, peer[0], peer[1], peer[2]}
}

func (c client) start(t *testing.T) {
	t.Helper()
	var b [1]byte
	if _, err := io.ReadFull(c.ready, b[:]); err != nil || b[0] != 1 {
		t.Fatal("missing ready byte", err)
	}
	send(t, c.probe.output, nonce)
	expect(t, c.probe.input, "status:"+nonce)
}

func answer(t *testing.T, token string) string {
	t.Helper()
	r, err := buildstatus.ParseRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	b, err := buildstatus.Reply(token, r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSession(t *testing.T) {
	s := volume(t)
	c := launch(t, s, "status:create")
	c.start(t)
	send(t, c.write.output, record)
	expect(t, c.write.input, answer(t, record))
	send(t, c.read.output, nonce)
	expect(t, c.read.input, answer(t, nonce))
	value := filepath.Join(s.Dir, "value")
	before, err := os.Stat(value)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"status:resume", "status:restore"} {
		c := launch(t, s, mode)
		expect(t, c.write.input, "")
		c.start(t)
		requests, want := nonce, answer(t, nonce)
		if mode == "status:restore" {
			more := strings.Repeat("a", 32)
			requests += more
			want += answer(t, more)
		}
		send(t, c.read.output, requests)
		expect(t, c.read.input, want)
		after, err := os.Stat(value)
		if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
			t.Fatalf("%s changed the saved file: %v", mode, err)
		}
	}
	data, err := os.ReadFile(value)
	if err != nil || string(data) != record {
		t.Fatal("record changed", err)
	}
}

func TestRejectChallenge(t *testing.T) {
	for _, token := range []string{"", nonce[:31], nonce + "x", strings.ToUpper(nonce), strings.Repeat("z", 32)} {
		s := volume(t)
		c := launch(t, s, "status:create")
		// Even an already queued write must wait for the challenge.
		send(t, c.write.output, record)
		send(t, c.probe.output, token)
		expect(t, c.probe.input, "")
		expect(t, c.write.input, "")
		expect(t, c.read.input, "")
		expect(t, c.ready, "\x01")
		if files, err := os.ReadDir(s.Dir); err != nil || len(files) != 0 {
			t.Fatal("unverified write", err)
		}
	}
}

func TestRejectVolume(t *testing.T) {
	s := volume(t)
	reject := func(mode string) {
		t.Helper()
		c := launch(t, s, mode)
		expect(t, c.ready, "")
		expect(t, c.probe.input, "")
		expect(t, c.write.input, "")
		expect(t, c.read.input, "")
	}
	reject("api:create")
	reject("status:resume")
	reject("status:restore")
	if err := os.WriteFile(filepath.Join(s.Dir, "value"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	reject("status:create")
	if err := os.Chmod(s.Dir, 0750); err != nil {
		t.Fatal(err)
	}
	reject("status:resume")
	if err := os.Chmod(s.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "pending"), []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	reject("status:restore")
	if data, err := os.ReadFile(filepath.Join(s.Dir, "pending")); err != nil || !bytes.Equal(data, []byte("partial")) {
		t.Fatal("modified staging file", err)
	}
}

func TestRejectOwner(t *testing.T) {
	// A fresh volume has no file whose ownership could mask a missing
	// directory check. Change only the IDs expected by the session.
	for _, field := range []string{"uid", "gid"} {
		t.Run(field, func(t *testing.T) {
			s := volume(t)
			if field == "uid" {
				s.UID++
			} else {
				s.GID++
			}
			c := launch(t, s, "status:create")
			var b [1]byte
			if n, err := c.ready.Read(b[:]); n != 0 || err != io.EOF {
				t.Fatalf("expected EOF before readiness, got %d bytes and %v", n, err)
			}
			expect(t, c.probe.input, "")
			expect(t, c.write.input, "")
			expect(t, c.read.input, "")
			if files, err := os.ReadDir(s.Dir); err != nil || len(files) != 0 {
				t.Fatal("changed a volume with the wrong owner", err)
			}
		})
	}
}

func TestRejectedCreate(t *testing.T) {
	s := volume(t)
	c := launch(t, s, "status:create")
	c.start(t)
	send(t, c.write.output, record+"x")
	expect(t, c.write.input, "")
	expect(t, c.read.input, "")
	if files, err := os.ReadDir(s.Dir); err != nil || len(files) != 0 {
		t.Fatal("malformed create touched the volume", err)
	}
}

func TestSupervisorSession(t *testing.T) {
	s := volume(t)
	r, err := buildstatus.ParseRecord(record)
	if err != nil {
		t.Fatal(err)
	}
	probe := func(pair exchange, op guest.StatusOperation) *guest.Probe {
		t.Helper()
		p, err := guest.NewStatusProbe(pair.output, pair.input, op, r)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	check := func(p *guest.Probe, token, want string) {
		t.Helper()
		got, err := p.Exchange(t.Context(), token)
		if err != nil || string(got) != want {
			t.Fatalf("expected %d bytes, got %d: %v", len(want), len(got), err)
		}
	}
	for _, mode := range []string{"status:create", "status:resume", "status:restore"} {
		c := launch(t, s, mode)
		var b [1]byte
		if _, err := io.ReadFull(c.ready, b[:]); err != nil || b[0] != 1 {
			t.Fatal(mode, "missing readiness", err)
		}
		check(probe(c.probe, guest.StatusChallenge), nonce, "status:"+nonce)
		if mode == "status:create" {
			check(probe(c.write, guest.StatusCreate), record, answer(t, record))
		} else {
			expect(t, c.write.input, "")
		}
		op, count := guest.StatusRead, 1
		if mode == "status:restore" {
			op, count = guest.StatusSeries, buildstatus.SeriesLimit
		}
		p := probe(c.read, op)
		for i := range count {
			token := fmt.Sprintf("%032x", i+1)
			check(p, token, answer(t, token))
		}
		if _, err := p.Exchange(t.Context(), nonce); err != os.ErrClosed {
			t.Fatal(mode, "read beyond budget", err)
		}
		expect(t, c.ready, "")
	}
}
