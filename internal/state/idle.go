package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Idle is separate from the manifest so a prepare cannot discard sleep intent.
// PendingTarget is the expected Docker state for an operation in progress.
// Older reservations have no target.
type Idle struct {
	Minutes       int               `json:"minutes"`
	Pinned        bool              `json:"pinned,omitempty"`
	Until         int64             `json:"active_until,omitempty"`
	Containers    []string          `json:"containers,omitempty"`
	Snapshot      string            `json:"snapshot,omitempty"`
	Services      map[string]string `json:"services,omitempty"`
	Pending       bool              `json:"pending,omitempty"`
	PendingTarget string            `json:"pending_target,omitempty"`
}

// Reserved also covers a partial stop or wake. Only a confirmed stop
// allows inventory to defer Docker checks.
func (p Idle) Reserved() bool { return len(p.Containers) > 0 }
func (p Idle) Sleeping() bool { return p.Reserved() && !p.Pending }
func (p Idle) Eligible(now time.Time) bool {
	return p.Minutes > 0 && !p.Pinned && !p.Reserved() && now.Unix() >= p.Until
}

func ReadIdle(dir string) (Idle, error) {
	var p Idle
	b, err := os.ReadFile(filepath.Join(dir, "idle.json"))
	if errors.Is(err, os.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	var record idleRecord
	err = json.Unmarshal(b, &record)
	p = record.Idle
	// Older versions wrote IDs before stop and never recorded the result.
	if p.Reserved() && !record.Confirmed {
		p.Pending = true
	}
	if p.Pending && !p.Reserved() {
		return Idle{}, errors.New("invalid idle reservation")
	}
	return p, err
}

type idleRecord struct {
	Idle
	Confirmed bool `json:"confirmed,omitempty"`
}

func (p Idle) Save(dir string) error {
	if !p.Pending {
		p.PendingTarget = ""
	}
	return WritePrivate(filepath.Join(dir, "idle.json"), idleRecord{p, p.Sleeping()})
}

func (p Idle) Awake(dir string) error {
	p.Containers = nil
	p.Services = nil
	p.Pending = false
	p.Snapshot = ""
	return p.Save(dir)
}
