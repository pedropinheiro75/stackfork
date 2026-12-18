// Package grant seals one disposable file for a pending guest launch.
package grant

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"sync/atomic"
	"time"
)

// Key is dedicated to file delivery for one boot. Never reuse a control key.
type Key [32]byte

func NewKey() Key {
	var key Key
	rand.Read(key[:])
	return key
}

// Scope identifies the job allowed to receive the fixed sample mount.
type Scope struct {
	Project    [32]byte
	Generation uint64
	Job        uint32
}

type Challenge [32]byte

var ErrDenied = errors.New("guest file grant denied")

const maxFile = 4096

func (s Scope) valid() bool {
	return s.Project != [32]byte{} && s.Generation != 0 && s.Job != 0
}

func (s Scope) binding(ch Challenge) []byte {
	b := append([]byte("stackfork/file/sample/v1"), s.Project[:]...)
	b = binary.BigEndian.AppendUint64(b, s.Generation)
	b = binary.BigEndian.AppendUint32(b, s.Job)
	return append(b, ch[:]...)
}

func (k Key) cipher() (cipher.AEAD, error) {
	block, err := aes.NewCipher(k[:])
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

// Seal consumes a disposable buffer. The sender must independently authorize
// the scope and authenticate the challenge before releasing a file.
func Seal(key Key, scope Scope, ch Challenge, value []byte) ([]byte, error) {
	defer clear(value)
	if key == (Key{}) || !scope.valid() || ch == (Challenge{}) || len(value) == 0 || len(value) > maxFile {
		return nil, ErrDenied
	}
	aead, err := key.cipher()
	if err != nil {
		return nil, err
	}
	return aead.Seal(nil, nil, value, scope.binding(ch)), nil
}

// Expect binds the next attempt to an authorized launch and a local installer.
// Cancel ctx to revoke admission. Cancellation cannot undo an admitted mount.
// The caller must discard the receiver on disconnect or boot replacement.
// The installer must not retain the buffer or include its contents in errors.
func Expect(ctx context.Context, key Key, scope Scope, install func([]byte) error) (Challenge, func([]byte) error, error) {
	if key == (Key{}) || !scope.valid() || install == nil || ctx.Err() != nil {
		return Challenge{}, nil, ErrDenied
	}
	var ch Challenge
	rand.Read(ch[:])
	expires := time.Now().Add(30 * time.Second)
	valid := func() bool { return ctx.Err() == nil && time.Now().Before(expires) }
	var used atomic.Bool
	receive := func(packet []byte) error {
		if used.Swap(true) {
			return ErrDenied
		}
		defer clear(key[:])
		if !valid() {
			return ErrDenied
		}
		aead, err := key.cipher()
		if err != nil {
			return err
		}
		n := len(packet) - aead.Overhead()
		if n < 1 || n > maxFile {
			return ErrDenied
		}
		value, err := aead.Open(nil, nil, packet, scope.binding(ch))
		if err != nil {
			return ErrDenied
		}
		defer clear(value)
		if !valid() {
			return ErrDenied
		}
		return install(value)
	}
	return ch, receive, nil
}
