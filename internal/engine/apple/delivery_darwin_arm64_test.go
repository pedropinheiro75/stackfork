//go:build enginevm

package apple

import (
	"errors"
	"io"
	"net"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/delivery"
	"github.com/pedropinheiro75/stackfork/internal/engine/grant"
)

type damagedStream struct {
	net.Conn
	truncate bool
}

func (s damagedStream) Write(b []byte) (int, error) {
	if s.truncate {
		return s.Conn.Write(b[:len(b)-1])
	}
	b[len(b)-1] ^= 1
	return s.Conn.Write(b)
}

func TestFileDelivery(t *testing.T) {
	for _, kind := range []string{"ok", "bad proof", "bad tag", "wrong key", "short request", "short response"} {
		t.Run(kind, func(t *testing.T) {
			host, guest := net.Pipe()
			defer host.Close()
			defer guest.Close()
			a := delivery.NewKeys()
			b := a
			switch kind {
			case "bad proof", "short request":
				guest = damagedStream{guest, kind == "short request"}
			case "bad tag", "short response":
				host = damagedStream{host, kind == "short response"}
			case "wrong key":
				b[32] ^= 1
			}
			result := make(chan error, 1)
			go func() {
				err := a.Offer(host)
				host.Close()
				result <- err
			}()
			calls := 0
			err := b.Request(guest, func(value []byte) error {
				calls++
				if string(value) != delivery.Marker {
					t.Error("wrong marker")
				}
				return nil
			})
			guest.Close()
			sent := <-result
			if a != (delivery.Keys{}) || b != (delivery.Keys{}) {
				t.Fatal("delivery keys retained")
			}
			var wantHost, wantGuest error
			wantCalls := 0
			switch kind {
			case "ok":
				wantCalls = 1
			case "bad proof":
				wantHost, wantGuest = grant.ErrDenied, io.EOF
			case "short request":
				wantHost, wantGuest = io.ErrUnexpectedEOF, io.ErrShortWrite
			case "short response":
				wantHost, wantGuest = io.ErrShortWrite, io.ErrUnexpectedEOF
			default:
				wantGuest = grant.ErrDenied
			}
			if calls != wantCalls || !errors.Is(sent, wantHost) || !errors.Is(err, wantGuest) {
				t.Fatalf("installs %d, offer %v, request %v", calls, sent, err)
			}
		})
	}
}
