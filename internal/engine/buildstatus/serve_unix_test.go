//go:build darwin || linux

package buildstatus

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func privateStore(t *testing.T) Store {
	t.Helper()
	s := newStore(t)
	if err := os.Chmod(s.Dir, 0700); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestServeCreate(t *testing.T) {
	s := privateStore(t)
	wire := examples[0].wire
	for _, bad := range []string{"", wire[1:], wire + "0", wire + wire, strings.ToUpper(wire)} {
		var out bytes.Buffer
		if err := s.Serve("create", strings.NewReader(bad), &out); err == nil || out.Len() != 0 {
			t.Fatal("answered a malformed create")
		}
	}
	var out bytes.Buffer
	if err := s.Serve("create", strings.NewReader(wire), &out); err != nil {
		t.Fatal(err)
	}
	want := `{"request":"01011a2b3c4d5e6f0000008000000000","revision":"1a2b3c4d5e6f","build":128,"result":"passed"}` + "       \n"
	if out.String() != want {
		t.Fatal("wrong create response")
	}
	out.Reset()
	if err := s.Serve("create", strings.NewReader(examples[1].wire), &out); err == nil || out.Len() != 0 {
		t.Fatal("answered a second create")
	}
	if got, err := s.Open(); err != nil || got != examples[0].record {
		t.Fatalf("wrong saved result: %+v, %v", got, err)
	}
}

type lostReply struct {
	calls int
	err   error
}

func (w *lostReply) Write(b []byte) (int, error) {
	w.calls++
	return len(b) - 1, w.err
}

func TestServeLostReply(t *testing.T) {
	s := privateStore(t)
	w := &lostReply{err: io.ErrClosedPipe}
	if err := s.Serve("create", strings.NewReader(examples[0].wire), w); !errors.Is(err, io.ErrClosedPipe) || w.calls != 1 {
		t.Fatal("did not propagate the lost reply exactly once")
	}
	// A separate reader can settle the outcome without another write.
	var out bytes.Buffer
	if err := s.Serve("read", strings.NewReader(challenge), &out); err != nil {
		t.Fatal(err)
	}
	if got, err := ParseReply(out.Bytes(), challenge); err != nil || got != examples[0].record {
		t.Fatal("lost the committed value")
	}
	w = &lostReply{}
	if err := s.Serve("series", strings.NewReader(challenge+challenge), w); err != io.ErrShortWrite || w.calls != 1 {
		t.Fatal("continued after a short write")
	}
}

func TestServeReadOnly(t *testing.T) {
	s := privateStore(t)
	for _, op := range []string{"read", "series", "other"} {
		var out bytes.Buffer
		if err := s.Serve(op, strings.NewReader(examples[0].wire), &out); err == nil || out.Len() != 0 {
			t.Fatalf("%s answered on an empty volume", op)
		}
	}
	if err := s.Create(examples[0].record); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(s.Dir, "pending")
	if err := os.WriteFile(pending, []byte("discard"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		op, input string
		ok        bool
		frames    int
	}{
		{"other", challenge, false, 0},
		{"read", challenge, true, 1},
		{"read", challenge + "x", false, 0},
		{"read", challenge[:31], false, 0},
		{"read", strings.ToUpper(challenge), false, 0},
		{"series", "", false, 0},
		{"series", challenge, true, 1},
		{"series", challenge + "a", false, 1},
		{"series", challenge + strings.ToUpper(challenge), false, 1},
		{"series", strings.Repeat(challenge, 31), true, 31},
		{"series", strings.Repeat(challenge, 32), true, 32},
		{"series", strings.Repeat(challenge, 32) + "x", false, 31},
	} {
		var out bytes.Buffer
		err := s.Serve(tc.op, strings.NewReader(tc.input), &out)
		if (err == nil) != tc.ok || out.Len() != tc.frames*ReplySize {
			t.Fatalf("%s with %d bytes: got %d bytes, %v", tc.op, len(tc.input), out.Len(), err)
		}
		for out.Len() > 0 {
			if got, err := ParseReply(out.Next(ReplySize), challenge); err != nil || got != examples[0].record {
				t.Fatal("wrong read response")
			}
		}
	}
	if data, err := os.ReadFile(pending); err != nil || string(data) != "discard" {
		t.Fatal("read changed pending")
	}
}

func TestServePrivateDirectory(t *testing.T) {
	for _, field := range []string{"mode", "uid", "gid"} {
		s := privateStore(t)
		switch field {
		case "mode":
			if err := os.Chmod(s.Dir, 0750); err != nil {
				t.Fatal(err)
			}
		case "uid":
			s.UID++
		case "gid":
			s.GID++
		}
		if err := s.Serve("create", strings.NewReader(examples[0].wire), io.Discard); err == nil {
			t.Fatalf("ignored %s", field)
		}
		if entries, err := os.ReadDir(s.Dir); err != nil || len(entries) != 0 {
			t.Fatalf("touched directory with wrong %s", field)
		}
	}
}

func TestServePrivateReads(t *testing.T) {
	for _, op := range []string{"read", "series"} {
		for _, field := range []string{"mode", "uid", "gid"} {
			t.Run(op+"/"+field, func(t *testing.T) {
				s := privateStore(t)
				if err := s.Create(examples[0].record); err != nil {
					t.Fatal(err)
				}
				switch field {
				case "mode":
					if err := os.Chmod(s.Dir, 0750); err != nil {
						t.Fatal(err)
					}
					// The committed file alone would still pass validation.
					if _, err := s.Open(); err != nil {
						t.Fatal(err)
					}
				case "uid":
					s.UID++
				case "gid":
					s.GID++
				}
				var out bytes.Buffer
				if err := s.Serve(op, strings.NewReader(challenge), &out); err == nil || out.Len() != 0 {
					t.Fatal("answered a read from an unsafe volume")
				}
			})
		}
	}
}

func TestServeOpenPipe(t *testing.T) {
	s := privateStore(t)
	if err := s.Create(examples[1].record); err != nil {
		t.Fatal(err)
	}
	pipe := func() (*os.File, *os.File) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close(); w.Close() })
		return r, w
	}
	in, send := pipe()
	recv, out := pipe()
	for _, f := range []*os.File{in, send, recv, out} {
		if err := f.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		err := s.Serve("series", in, out)
		out.Close()
		done <- err
	}()
	for _, token := range []string{challenge, strings.Repeat("b", 32)} {
		if _, err := io.WriteString(send, token); err != nil {
			t.Fatal(err)
		}
		var buf [ReplySize]byte
		if _, err := io.ReadFull(recv, buf[:]); err != nil {
			t.Fatal(err)
		}
		if got, err := ParseReply(buf[:], token); err != nil || got != examples[1].record {
			t.Fatal("reply before EOF did not match this request")
		}
	}
	if err := send.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
