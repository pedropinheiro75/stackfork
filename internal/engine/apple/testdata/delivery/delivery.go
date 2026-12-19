// Package delivery exchanges one public marker before the diskless
// fixture starts its control session. Both ends know the launch in advance.
package delivery

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/grant"
)

const Marker = "disposable sample"

type Stream interface {
	io.ReadWriter
	SetDeadline(time.Time) error
}

// Keys holds independent proof and file keys for this boot only.
type Keys [64]byte

func NewKeys() Keys {
	var keys Keys
	rand.Read(keys[:])
	return keys
}

func ControlScope() grant.Scope {
	return grant.Scope{Project: sha256.Sum256([]byte("diskless")), Generation: 1, Job: 1}
}

func (k *Keys) proof(s grant.Scope, ch grant.Challenge) []byte {
	mac := hmac.New(sha256.New, k[:32])
	mac.Write([]byte("stackfork/test/sample-request/v1"))
	mac.Write(s.Project[:])
	mac.Write(binary.BigEndian.AppendUint64(nil, s.Generation))
	mac.Write(binary.BigEndian.AppendUint32(nil, s.Job))
	mac.Write(ch[:])
	return mac.Sum(nil)
}

func send(c Stream, b []byte) error {
	n, err := c.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

// Offer runs once on the host. An invalid proof gets no reply.
func (k *Keys) Offer(c Stream, scope grant.Scope, authorize func() bool) error {
	defer clear(k[:])
	if err := c.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	var request [64]byte
	if _, err := io.ReadFull(c, request[:]); err != nil {
		return err
	}
	ch := grant.Challenge(request[:32])
	if [32]byte(k[:32]) == [32]byte{} || !hmac.Equal(request[32:], k.proof(scope, ch)) || authorize == nil || !authorize() {
		return grant.ErrDenied
	}
	packet, err := grant.Seal(grant.Key(k[32:]), scope, ch, []byte(Marker))
	if err != nil {
		return err
	}
	return send(c, packet)
}

// Request runs in guest init. Only a verified reply may start the job.
func (k *Keys) Request(c Stream, scope grant.Scope, install func([]byte) error) error {
	defer clear(k[:])
	if [32]byte(k[:32]) == [32]byte{} {
		return grant.ErrDenied
	}
	deadline := time.Now().Add(5 * time.Second)
	if err := c.SetDeadline(deadline); err != nil {
		return err
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	ch, receive, err := grant.Expect(ctx, grant.Key(k[32:]), scope, install)
	if err != nil {
		return err
	}
	if err := send(c, append(ch[:], k.proof(scope, ch)...)); err != nil {
		return err
	}
	// The response always carries the fixed marker, 12-byte nonce and 16-byte tag.
	var packet [len(Marker) + 12 + 16]byte
	if _, err := io.ReadFull(c, packet[:]); err != nil {
		return err
	}
	if err := receive(packet[:]); err != nil {
		return err
	}
	if receive(packet[:]) != grant.ErrDenied {
		return grant.ErrDenied
	}
	return nil
}
