package runs

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/state"
)

// ErrBusy is wrapped by the error Begin returns when another run holds the lock.
var ErrBusy = errors.New("another run is in progress for this instance")

// ponytail: constants and a test-tunable wait; see design D5 and D6.
const keepRuns = 20

var lockWait = 2 * time.Second

func lockPath(dir string) string { return filepath.Join(dir, ".run.lock") }

// Begin takes the instance's run lock (retrying for up to 2 s, or once with
// Meta.NoWait, or the one in Meta.Held), marks the runs of dead processes interrupted, assigns the next
// id, applies retention and writes the new run. Call Finish to release the lock.
func Begin(dir string, m Meta) (*Run, error) {
	lock := m.Held
	if lock == nil {
		deadline := time.Now().Add(lockWait)
		if m.NoWait {
			deadline = time.Time{}
		}
		var err error
		if lock, err = acquire(dir, deadline, state.TryLock); err != nil {
			return nil, err
		}
	}
	// Only with the lock: who held it until now can have removed the instance.
	if err := os.MkdirAll(runsDir(dir), 0o700); err != nil {
		lock.Release()
		return nil, err
	}
	ids := listIDs(dir)
	m.executionProofs = map[string]string{}
	for _, id := range ids {
		// We hold the lock, so no stored `running` run has an owner.
		if r, err := load(dir, id); err == nil {
			for key, hash := range r.ExecutionProofs {
				m.executionProofs[key] = hash
			}
			for _, task := range r.Steps {
				if task.ExecutedHash != "" {
					m.executionProofs[r.Mode+":"+task.ID] = task.ExecutedHash
				}
			}
			if r.Outcome == Running {
				markInterrupted(r)
				r.EndedAt = r.lastWrite()
				r.save()
			}
		}
	}
	next := 1
	if n := len(ids); n > 0 {
		next = ids[n-1] + 1
	}
	r, err := newRun(dir, m, next)
	if err != nil {
		lock.Release()
		return nil, err
	}
	r.lock = lock
	ids = append(ids, next)
	for len(ids) > keepRuns {
		os.Remove(filepath.Join(runsDir(dir), itoa(ids[0])+".json"))
		os.RemoveAll(filepath.Join(runsDir(dir), itoa(ids[0])))
		ids = ids[1:]
	}
	return r, nil
}

// acquire tries to take the run lock until the deadline, and at least once. The removal of
// an instance can take the directory away before the file of the lock opens. The next try
// makes a new one. When it is still missing at the deadline, the caller gets that error.
// Every other error ends the wait at once.
func acquire(dir string, deadline time.Time, tryLock func(string) (*state.Lock, error)) (*state.Lock, error) {
	for {
		// Nothing below it: who holds the lock can be removing the instance.
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		lock, err := tryLock(lockPath(dir))
		if err == nil {
			return lock, nil
		}
		busy := errors.Is(err, state.ErrLocked)
		if !busy && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if time.Now().After(deadline) {
			if busy {
				return nil, busyError(dir)
			}
			return nil, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// Hold takes the run lock once, for a reader that must not race a run.
// Release the returned lock when done.
func Hold(dir string) (*state.Lock, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l, err := state.TryLock(lockPath(dir))
	if errors.Is(err, state.ErrLocked) {
		return nil, busyError(dir)
	}
	return l, err
}

func busyError(dir string) error {
	ids := listIDs(dir)
	for i := len(ids) - 1; i >= 0; i-- {
		if r, err := load(dir, ids[i]); err == nil && r.Outcome == Running {
			return fmt.Errorf("%w (run %d, %s from %s, started %d s ago)", ErrBusy, r.ID, r.Command, r.Trigger,
				int(time.Since(r.StartedAt).Seconds()))
		}
	}
	return ErrBusy
}

// lastWrite is the last sign of life of a run whose process died: its file, or the
// log of the step that it was at. Nobody wrote down when it died, and the next run
// can come hours later.
func (r *Run) lastWrite() time.Time {
	at := r.StartedAt
	files := []string{itoa(r.ID) + ".json"}
	for i, s := range r.Steps {
		files = append(files, filepath.Join(itoa(r.ID), logFileName(s.ID, i+1)))
	}
	for _, f := range files {
		if fi, err := os.Stat(filepath.Join(runsDir(r.dir), f)); err == nil && fi.ModTime().After(at) {
			at = fi.ModTime()
		}
	}
	return at.UTC()
}

// markInterrupted applies the D7 result to r in memory.
func markInterrupted(r *Run) {
	r.Outcome = Interrupted
	for _, s := range r.Steps {
		if s.State == StepRunning {
			s.State, s.Reason = Failed, "interrupted"
		}
	}
}

// listIDs returns the ids that have a <id>.json file, ascending.
func listIDs(dir string) []int {
	ents, _ := os.ReadDir(runsDir(dir))
	var ids []int
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if n, err := strconv.Atoi(name); ok && err == nil && n > 0 && !e.IsDir() {
			ids = append(ids, n)
		}
	}
	sort.Ints(ids)
	return ids
}

// load reads one run file. The result has no lock and is for reading.
func load(dir string, id int) (*Run, error) {
	b, err := os.ReadFile(filepath.Join(runsDir(dir), itoa(id)+".json"))
	if err != nil {
		return nil, err
	}
	var r Run
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	if r.Schema != schema || r.ID != id {
		return nil, fmt.Errorf("run %d: unsupported schema %d", id, r.Schema)
	}
	r.dir = dir
	for i, s := range r.Steps {
		s.run, s.index = &r, i+1
	}
	return &r, nil
}

// Busy reports whether a run holds the instance's run lock right now.
func Busy(dir string) bool { return state.Held(lockPath(dir)) }
