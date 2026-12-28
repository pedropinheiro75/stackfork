//go:build enginevm

package apple

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

var (
	errStatusSession = errors.New("invalid build status session")
	errStatusReply   = errors.New("unexpected build status reply")
)

// statusSession holds the host side of one build status boot. The record
// is the caller's claim. A matching reply shows that the guest returned
// that claim. It does not show that the build ran or passed.
type statusSession struct {
	phase  string
	owner  [32]byte
	record buildstatus.Record
}

func newStatusSession(phase string, owner [32]byte, record buildstatus.Record) (statusSession, error) {
	s := statusSession{phase: phase, owner: owner, record: record}
	if _, err := s.encode(); err != nil {
		return statusSession{}, err
	}
	return s, nil
}

// encode checks the whole session and returns the canonical record. Every
// use goes through it, so a zero or altered session fails there too.
func (s statusSession) encode() (string, error) {
	switch s.phase {
	case "status:create", "status:resume", "status:restore":
	default:
		return "", errStatusSession
	}
	if s.owner == ([32]byte{}) {
		return "", errStatusSession
	}
	return s.record.Encode()
}

// payload returns the status-trial file for guest init: relay key, owner,
// record and phase. It contains the key, so keep it private to one boot.
func (s statusSession) payload(key relay.Key) ([]byte, error) {
	record, err := s.encode()
	if err != nil {
		return nil, err
	}
	if key == (relay.Key{}) {
		return nil, errStatusSession
	}
	return slices.Concat(key[:], s.owner[:], []byte(record+s.phase)), nil
}

// identity binds the owner, record and image in the disk marker and the
// relay route. An invalid session has no identity. The relay refuses the
// zero value.
func (s statusSession) identity() [32]byte {
	record, err := s.encode()
	if err != nil {
		return [32]byte{}
	}
	return sha256.Sum256(append(s.owner[:], record+guest.StatusPin...))
}

// exchange runs every call for this phase on a link opened with the same
// phase and identity. Discard the link after an error.
func (s statusSession) exchange(ctx context.Context, link *relay.Link) error {
	record, err := s.encode()
	if err != nil {
		return err
	}
	if link == nil {
		return errStatusSession
	}
	if s.phase == "status:create" {
		// A lost reply leaves the outcome unknown. Never retry the write.
		if err := s.call(ctx, link, 1, record); err != nil {
			return err
		}
	}
	count := 1
	if s.phase == "status:restore" {
		count = buildstatus.SeriesLimit
	}
	for range count {
		if err := s.read(ctx, link); err != nil {
			return err
		}
	}
	return nil
}

// read makes one call with a fresh challenge. The link decides how many of
// them the phase allows.
func (s statusSession) read(ctx context.Context, link *relay.Link) error {
	var token [16]byte
	rand.Read(token[:])
	return s.call(ctx, link, 2, hex.EncodeToString(token[:]))
}

// call requires the record of this session in the reply to exactly this
// token.
func (s statusSession) call(ctx context.Context, link *relay.Link, slot byte, token string) error {
	body, err := link.Call(ctx, slot, []byte(token))
	if err != nil {
		return err
	}
	got, err := buildstatus.ParseReply(body, token)
	if err != nil || got != s.record {
		return errStatusReply
	}
	return ctx.Err()
}
