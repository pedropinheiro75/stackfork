package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Idle is separate from the manifest so a prepare cannot discard sleep intent.
// Only a completed explicit start or stop, or a successful wake, clears it.
type Idle struct {
	Minutes    int      `json:"minutes"`
	Pinned     bool     `json:"pinned,omitempty"`
	Until      int64    `json:"active_until,omitempty"`
	Containers []string `json:"containers,omitempty"`
	Snapshot   string   `json:"snapshot,omitempty"`
}

func (p Idle) Sleeping() bool { return len(p.Containers) > 0 }
func (p Idle) Eligible(now time.Time) bool {
	return p.Minutes > 0 && !p.Pinned && !p.Sleeping() && now.Unix() >= p.Until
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
	err = json.Unmarshal(b, &p)
	return p, err
}

func (p Idle) Save(dir string) error { return WritePrivate(filepath.Join(dir, "idle.json"), p) }

func (p Idle) Awake(dir string) error {
	p.Containers = nil
	p.Snapshot = ""
	return p.Save(dir)
}
