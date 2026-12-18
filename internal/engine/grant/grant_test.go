package grant

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

var job = Scope{Project: [32]byte{7}, Generation: 12, Job: 3}

func packet(t *testing.T, key Key, scope Scope, challenge Challenge, size int) []byte {
	t.Helper()
	input := bytes.Repeat([]byte{42}, size)
	p, err := Seal(key, scope, challenge, input)
	if err != nil || !bytes.Equal(input, make([]byte, size)) {
		t.Fatal("seal or input cleanup failed", err)
	}
	return p
}

func TestConsume(t *testing.T) {
	for _, size := range []int{1, 4096} {
		for _, fail := range []bool{false, true} {
			key := NewKey()
			var retained []byte
			var want error
			if fail {
				want = errors.New("mount failed")
			}
			challenge, receive, err := Expect(t.Context(), key, job, func(v []byte) error {
				if !bytes.Equal(v, bytes.Repeat([]byte{42}, size)) {
					t.Fatal("wrong file content")
				}
				retained = v
				return want
			})
			if err != nil {
				t.Fatal(err)
			}
			p := packet(t, key, job, challenge, size)
			copyOfPacket := bytes.Clone(p)
			if err := receive(p); err != want || !bytes.Equal(retained, make([]byte, size)) || !bytes.Equal(p, copyOfPacket) {
				t.Fatal("wrong result or cleanup", err)
			}
			if !errors.Is(receive(p), ErrDenied) {
				t.Fatal("accepted replay")
			}
		}
	}
}

func TestReject(t *testing.T) {
	for _, kind := range []string{"boot", "project", "generation", "job", "challenge", "nonce", "body", "tag", "short", "empty", "long", "revoked"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			key := NewKey()
			ch, receive, err := Expect(ctx, key, job, func([]byte) error {
				t.Fatal("unexpected delivery")
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			valid := packet(t, key, job, ch, 4)
			scope := job
			switch kind {
			case "boot":
				key = NewKey()
			case "project":
				scope.Project[0]++
			case "generation":
				scope.Generation++
			case "job":
				scope.Job++
			case "challenge":
				ch[0]++
			case "revoked":
				cancel()
			}
			p := packet(t, key, scope, ch, 4)
			switch kind {
			case "nonce":
				p[0]++
			case "body":
				p[12]++
			case "tag":
				p[len(p)-1]++
			case "short":
				p = p[:len(p)-1]
			case "empty":
				p = nil
			case "long":
				p = make([]byte, 4096+28+1)
			}
			if receive(p) != ErrDenied || receive(valid) != ErrDenied {
				t.Fatal("expected a single refused attempt")
			}
		})
	}
}

func TestAdmission(t *testing.T) {
	key := NewKey()
	use := func([]byte) error { return nil }
	ch := Challenge{1}
	for _, scope := range []Scope{{Generation: 1, Job: 1}, {Project: job.Project, Job: 1}, {Project: job.Project, Generation: 1}} {
		if _, _, err := Expect(t.Context(), key, scope, use); err != ErrDenied {
			t.Fatal("invalid scope")
		}
		if _, err := Seal(key, scope, ch, []byte{1}); err != ErrDenied {
			t.Fatal("sealed invalid scope")
		}
	}
	if _, _, err := Expect(t.Context(), Key{}, job, use); err != ErrDenied {
		t.Fatal("zero key")
	}
	if _, _, err := Expect(t.Context(), key, job, nil); err != ErrDenied {
		t.Fatal("missing receiver")
	}
	if _, err := Seal(Key{}, job, ch, []byte{1}); err != ErrDenied {
		t.Fatal("sealed without a key")
	}
	if _, err := Seal(key, job, Challenge{}, []byte{1}); err != ErrDenied {
		t.Fatal("sealed without a challenge")
	}
	for _, n := range []int{0, 4097} {
		b := bytes.Repeat([]byte{1}, n)
		if _, err := Seal(key, job, ch, b); err != ErrDenied || !bytes.Equal(b, make([]byte, n)) {
			t.Fatal("invalid input size or cleanup")
		}
	}
}

func TestExpiration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		key := NewKey()
		ch, receive, err := Expect(t.Context(), key, job, func([]byte) error { t.Fatal("expired"); return nil })
		if err != nil {
			t.Fatal(err)
		}
		p := packet(t, key, job, ch, 1)
		time.Sleep(30 * time.Second)
		if receive(p) != ErrDenied {
			t.Fatal("expired packet allowed")
		}
	})
}

func TestConcurrent(t *testing.T) {
	key := NewKey()
	var calls, successes atomic.Int32
	ch, receive, err := Expect(t.Context(), key, job, func([]byte) error {
		calls.Add(1)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	p := packet(t, key, job, ch, 42)
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if err := receive(p); err == nil {
				successes.Add(1)
			} else if err != ErrDenied {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 1 || successes.Load() != 1 {
		t.Fatal("expected exactly one delivery")
	}
}

func TestPanic(t *testing.T) {
	var retained []byte
	key := NewKey()
	ch, receive, err := Expect(t.Context(), key, job, func(v []byte) error {
		retained = v
		panic("fixture")
	})
	if err != nil {
		t.Fatal(err)
	}
	p := packet(t, key, job, ch, 8)
	defer func() {
		if recover() != "fixture" || !bytes.Equal(retained, make([]byte, 8)) || receive(p) != ErrDenied {
			t.Fatal("panic cleanup or replay")
		}
	}()
	receive(p)
}
