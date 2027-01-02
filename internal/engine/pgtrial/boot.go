//go:build linux || darwin

package pgtrial

import (
	"encoding/binary"
	"errors"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// VisitBoot supplies one trusted counter session. Control is the digest
// of the stopped PostgreSQL control file. Check it under the volume lease
// before starting the database. Both jobs must check Prior at readiness.
type VisitBoot struct {
	Fresh   bool
	Prior   int64
	Control [32]byte
}

const (
	createTable = 1
	openTable   = 2
)

// Use an explicit operation byte. A binary bool accepts any nonzero value.
type visitRecord struct {
	Version    byte
	Operation  byte
	Project    [32]byte
	Generation uint64
	Prior      int64
	Control    [32]byte
}

var errVisitBoot = errors.New("invalid counter boot record")

func (r visitRecord) valid() bool {
	if r.Version != 1 || r.Project == [32]byte{} || r.Control == [32]byte{} {
		return false
	}
	// The journal starts stopped at 1. Only its first reservation can
	// create the table. An empty restored table is still a reopen.
	switch r.Operation {
	case createTable:
		return r.Generation == 2 && r.Prior == 0
	case openTable:
		return r.Generation > 2 && r.Prior >= 0
	}
	return false
}

// Encode checks the reservation while the caller owns the journal.
// Keep that ownership through launch. The trial uses volume A and service 1.
func (b VisitBoot) Encode(store *recovery.Store, start recovery.Record) ([]byte, error) {
	r := visitRecord{
		Version: 1, Operation: openTable, Project: start.Project,
		Generation: start.Generation, Prior: b.Prior, Control: b.Control,
	}
	if b.Fresh {
		r.Operation = createTable
	}
	if store == nil || start.Phase != recovery.Starting || start.Volume != 1 || !r.valid() {
		return nil, errVisitBoot
	}
	current, err := store.Load(start.Key)
	if err != nil {
		return nil, err
	}
	if current != start {
		return nil, recovery.ErrStale
	}
	return binary.Append(nil, binary.BigEndian, r)
}

// DecodeVisitBoot checks the trusted boot input against the expected
// relay route. The caller supplies the route independently of data.
func DecodeVisitBoot(data []byte, route relay.Route) (VisitBoot, error) {
	var r visitRecord
	n, err := binary.Decode(data, binary.BigEndian, &r)
	if err != nil || n != len(data) || !r.valid() || route.Service != 1 ||
		r.Project != route.Project || r.Generation != route.Generation {
		return VisitBoot{}, errVisitBoot
	}
	return VisitBoot{Fresh: r.Operation == createTable, Prior: r.Prior, Control: r.Control}, nil
}
