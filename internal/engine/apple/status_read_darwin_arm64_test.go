//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

// evidence adds the inode and link count of every saved file to tree.
func (s statusTrial) evidence(t *testing.T) string {
	t.Helper()
	var out strings.Builder
	out.WriteString(s.tree(t))
	err := filepath.WalkDir(s.base, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		st := info.Sys().(*syscall.Stat_t)
		fmt.Fprintln(&out, path, st.Ino, st.Nlink)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// statusReader reads one stored trial through the fake guest. Its private
// copies go to temp, which the test owns.
type statusReader struct {
	statusTrial
	bundle, kernel, entry, temp string
	power                       func() (powerState, error)
}

// newStatusReader stores a record. The mode selects what the fake guest
// does when a read boots the copy.
func newStatusReader(t *testing.T, bundle, kernel string, mode uint32) statusReader {
	t.Helper()
	r := statusReader{
		statusTrial: newStatusTrial(t), bundle: bundle, kernel: kernel,
		entry: statusEntry(t, fakeOnRead+mode), temp: physicalTemp(t), power: steadyPower,
	}
	if err := createStatus(t.Context(), r.root, r.base, bundle, kernel, r.entry, steadyPower); err != nil {
		t.Fatal(err, guestFault(r.statusTrial))
	}
	r.checkStored(t, r.entry)
	return r
}

func (r statusReader) read(ctx context.Context) error {
	return readStatusWith(ctx, r.root, r.base, r.bundle, r.kernel, r.entry, r.temp, r.power)
}

func (r statusReader) fault() string {
	data, _ := os.ReadFile(filepath.Join(r.temp, fakeFault))
	return string(data)
}

// booted returns the fake launcher's PID once it has a call to answer.
func (r statusReader) booted() int {
	paths, _ := filepath.Glob(filepath.Join(r.temp, "sf-read-*", "boot", fakeReceived))
	if len(paths) != 1 {
		return 0
	}
	data, _ := os.ReadFile(paths[0])
	pid, _ := strconv.Atoi(string(data))
	return pid
}

func (r statusReader) checkRemoved(t *testing.T) {
	t.Helper()
	if left, err := filepath.Glob(filepath.Join(r.temp, "sf-read-*")); err != nil || len(left) != 0 {
		t.Fatal("kept a private copy of the disk", left, err)
	}
}

// The journal generation and the relay generation both happen to be two
// for a read. Keep them apart from the first launch.
func TestStatusReadRoute(t *testing.T) {
	for phase, want := range map[string]uint64{"status:create": 1, "status:resume": 2, "status:restore": 0} {
		s := openStatusSession(t, phase, statusClaims[0].record)
		route, err := statusLaunch{session: s}.route()
		if (err == nil) != (want != 0) || route.Generation != want {
			t.Fatal("wrong launch route", phase, route.Generation, err)
		}
		if err == nil && (route.Project != s.identity() || route.Service != 1) {
			t.Fatal("wrong route identity", phase)
		}
	}
}

func TestStatusRead(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	for _, tc := range []struct {
		name string
		mode uint32
	}{
		{"changed copy", fakeStored},
		// A mount that writes nothing is as good as one that does.
		{"unchanged copy", fakeUnwritten},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatusReader(t, bundle, kernel, tc.mode)
			before := r.evidence(t)
			// A read needs no service port and must not take it.
			held, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", r.port))
			if err != nil {
				t.Fatal(err)
			}
			defer held.Close()
			for range 2 {
				if err := r.read(t.Context()); err != nil {
					t.Fatal(err, r.fault())
				}
				r.checkRemoved(t)
				if r.evidence(t) != before {
					t.Fatal("read changed the preparation")
				}
			}
			data, err := os.ReadFile(filepath.Join(r.temp, fakeReads))
			if err != nil {
				t.Fatal(err)
			}
			seen := strings.Fields(string(data))
			if len(seen) != 2 || seen[0] == seen[1] || slices.Contains(seen, r.entry) {
				t.Fatal("expected one fresh challenge in each read", len(seen))
			}
		})
	}
}

// Every refusal must come before a boot and leave the evidence as it is,
// even when that evidence is incomplete.
func TestStatusReadRefusals(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	r := newStatusReader(t, bundle, kernel, fakeStored)
	r.power = func() (powerState, error) {
		t.Error("refused read reached the launcher")
		return steadyPower()
	}
	refuse := func(name string, r statusReader) {
		t.Helper()
		before := r.evidence(t)
		if err := r.read(t.Context()); err == nil {
			t.Fatal("expected a refusal", name)
		}
		if left, err := os.ReadDir(r.temp); err != nil || len(left) != 0 {
			t.Fatal("refusal copied the disk", name, left, err)
		}
		if r.evidence(t) != before {
			t.Fatal("refusal changed the preparation", name)
		}
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	for name, entry := range map[string]string{
		"empty": "", "newline": r.entry + "\n", "upper": strings.ToUpper(statusRecord),
		"build": statusEntry(t, fakeStored), "result": r.entry[:3] + "1" + r.entry[4:],
	} {
		bad := r
		bad.entry = entry
		refuse("record "+name, bad)
	}

	links := physicalTemp(t)
	for name, target := range map[string]string{"root": r.root, "state": r.base} {
		must(os.Symlink(target, filepath.Join(links, name)))
	}
	bad := r
	bad.root = filepath.Join(links, "root")
	refuse("linked root", bad)
	bad = r
	bad.kernel = ""
	refuse("missing kernel", bad)
	// The tree of a linked state directory has only the link. Compare the
	// real one.
	before := r.evidence(t)
	if err := readStatusWith(t.Context(), r.root, filepath.Join(links, "state"), bundle, kernel, r.entry, r.temp, r.power); err == nil {
		t.Fatal("accepted a linked state directory")
	}
	if r.evidence(t) != before {
		t.Fatal("refusal changed the preparation")
	}

	for _, path := range []string{
		filepath.Join(r.root, ".git", "HEAD"), filepath.Join(r.root, "compose.yaml"),
		filepath.Join(r.base, r.project, "manifest.json"), filepath.Join(r.base, r.project, "compose.json"),
		filepath.Join(bundle, "status"), filepath.Join(bundle, "init"), filepath.Join(bundle, "launcher"),
		filepath.Join(bundle, "blank.img"), filepath.Join(kernel, "Image"), filepath.Join(kernel, "ext4.ko"),
	} {
		data, err := os.ReadFile(path)
		must(err)
		changed := bytes.Clone(data)
		changed[len(changed)/2] ^= 1
		writeTrialFile(t, path, changed)
		refuse("changed "+path, r)
		writeTrialFile(t, path, data)
	}

	// Keep the saved bytes outside the preparation. Each case starts from
	// a new journal with the same contents.
	receipt, volume, disk := filepath.Join(r.journal, statusReceiptFile), filepath.Join(r.journal, "volume-00000001"), filepath.Join(r.journal, "volume.img")
	saved := map[string][]byte{}
	for _, path := range []string{receipt, volume, disk} {
		data, err := os.ReadFile(path)
		must(err)
		saved[path] = data
	}
	reset := func() {
		t.Helper()
		must(os.RemoveAll(r.journal))
		must(os.Mkdir(r.journal, 0700))
		for path, data := range saved {
			writeTrialFile(t, path, data)
		}
	}
	outside := physicalTemp(t)
	for path, data := range saved {
		name := filepath.Base(path)
		reset()
		changed := bytes.Clone(data)
		changed[len(changed)/2] ^= 1
		writeTrialFile(t, path, changed)
		refuse("changed "+name, r)
		writeTrialFile(t, path, data[:len(data)-1])
		refuse("truncated "+name, r)
		must(os.Remove(path))
		refuse("missing "+name, r)
		reset()
		must(os.Chmod(path, 0640))
		refuse("shared "+name, r)
		must(os.Chmod(path, 0600))
		other := filepath.Join(outside, name)
		must(os.Link(path, other))
		refuse("second link to "+name, r)
		must(os.Remove(path))
		must(os.Symlink(other, path))
		refuse("symlink to "+name, r)
	}

	for _, name := range []string{"pending", ".tmp-1", ".disk-1", "volume-00000002"} {
		reset()
		writeTrialFile(t, filepath.Join(r.journal, name), nil)
		refuse("extra "+name, r)
	}
	reset()
	must(os.Mkdir(filepath.Join(r.journal, "boot"), 0700))
	refuse("boot files", r)

	reset()
	must(os.Chmod(r.journal, 0750))
	refuse("shared journal", r)
	must(os.Chmod(r.journal, 0700))
	moved := filepath.Join(outside, "journal")
	must(os.Rename(r.journal, moved))
	must(os.Symlink(moved, r.journal))
	refuse("linked journal", r)
	must(os.Remove(r.journal))
	refuse("missing journal", r)

	// The same receipt in another encoding is not the writer's file.
	reset()
	var compact bytes.Buffer
	must(json.Compact(&compact, saved[receipt]))
	writeTrialFile(t, receipt, compact.Bytes())
	refuse("compact receipt", r)

	p, err := readPreparedStatus(r.root, r.base)
	must(err)
	key := recovery.Key{Project: p.owner(), Volume: 1}
	other := key
	other.Project[0] ^= 1
	launch := []recovery.Phase{recovery.Starting, recovery.Ready, recovery.Stopped}
	for _, tc := range []struct {
		name   string
		key    recovery.Key
		phases []recovery.Phase
	}{
		{"unused", key, nil},
		{"starting", key, launch[:1]},
		{"ready", key, launch[:2]},
		{"sleeping", key, []recovery.Phase{recovery.Starting, recovery.Ready, recovery.Sleeping}},
		{"later generation", key, slices.Concat(launch, launch)},
		{"other owner", other, launch},
	} {
		dir := filepath.Join(physicalTemp(t), "journal")
		must(os.Mkdir(dir, 0700))
		store, err := recovery.Open(dir)
		must(err)
		record, err := store.Create(tc.key)
		must(err)
		for _, phase := range tc.phases {
			record, err = store.Update(record, phase)
			must(err)
		}
		must(store.Close())
		data, err := os.ReadFile(filepath.Join(dir, "volume-00000001"))
		must(err)
		reset()
		writeTrialFile(t, volume, data)
		refuse("journal "+tc.name, r)
	}

	reset()
	store, err := recovery.OpenCommitted(r.journal)
	must(err)
	refuse("active owner", r)
	must(store.Close())

	// The restored evidence is still readable, so nothing above was refused
	// for another reason.
	r.power = steadyPower
	if err := r.read(t.Context()); err != nil {
		t.Fatal(err, r.fault())
	}
}

// A preparation without a finished attempt has nothing to read. The read
// must not turn it into one.
func TestStatusReadUnfinished(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	s := newStatusTrial(t)
	r := statusReader{
		statusTrial: s, bundle: bundle, kernel: kernel,
		entry: statusEntry(t, fakeLost), temp: physicalTemp(t), power: steadyPower,
	}
	before := r.evidence(t)
	if err := r.read(t.Context()); err == nil || r.evidence(t) != before {
		t.Fatal("expected an unchanged refusal without an attempt", err)
	}
	s.unclaimed(t)
	if err := createStatus(t.Context(), s.root, s.base, bundle, kernel, r.entry, steadyPower); !errors.Is(err, ErrStatusAttempt) {
		t.Fatal("expected an unfinished attempt", err, guestFault(s))
	}
	before = r.evidence(t)
	if err := r.read(t.Context()); err == nil || r.evidence(t) != before {
		t.Fatal("expected an unchanged refusal of an unfinished attempt", err)
	}
	s.checkUnfinished(t)
	r.checkRemoved(t)
}

// Every case fails after the copy. The original must stay complete.
func TestStatusReadFailures(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	for _, tc := range []struct {
		name string
		mode uint32
		want error
	}{
		{"cancel", fakeSilent, context.Canceled},
		{"suspend", fakeStored, nil},
		{"changed checkout", fakeStored, composeplan.ErrIdentity},
		{"replaced source", fakeStored, errStatusEvidence},
		{"lost reply", fakeLost, nil},
		{"other record", fakeOther, errStatusReply},
		{"extra job", fakeExtraJob, errStatusJob},
		{"unclean exit", fakeUnclean, nil},
		{"replaced copy", fakeReplaced, recovery.ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatusReader(t, bundle, kernel, tc.mode)
			before := r.evidence(t)
			compose, disk := filepath.Join(r.root, "compose.yaml"), filepath.Join(r.journal, "volume.img")
			source, err := os.Stat(compose)
			if err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(compose)
			if err != nil {
				t.Fatal(err)
			}
			aside := filepath.Join(physicalTemp(t), "volume.img")
			journal, err := os.Stat(r.journal)
			if err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			launcher := make(chan int, 1)
			reader := r
			var once sync.Once
			switch tc.name {
			case "cancel":
				go func() {
					// The guest has the challenge but has not replied.
					for ctx.Err() == nil {
						pid := r.booted()
						if pid == 0 {
							time.Sleep(5 * time.Millisecond)
							continue
						}
						// The reader still owns the journal.
						if err := r.read(t.Context()); !errors.Is(err, syscall.EWOULDBLOCK) {
							t.Error("expected a second reader to be refused", err)
						}
						if ports.Listening(r.port) || ports.Bound(r.port) {
							t.Error("read holds the service port")
						}
						launcher <- pid
						cancel()
					}
				}()
			case "suspend":
				// The Mac stays awake. Only the sampled time changes.
				reader.power = func() (powerState, error) {
					state, err := steadyPower()
					if r.booted() != 0 {
						state.wake = "later"
					}
					return state, err
				}
			case "changed checkout":
				// The first sample comes after the copy and before launch.
				reader.power = func() (powerState, error) {
					once.Do(func() { writeTrialFile(t, compose, []byte("services: {}\n")) })
					return steadyPower()
				}
			case "replaced source":
				// The same bytes in another file are not the original disk.
				reader.power = func() (powerState, error) {
					once.Do(func() {
						data, err := os.ReadFile(disk)
						if err := errors.Join(err, os.Rename(disk, aside)); err != nil {
							t.Error(err)
						}
						writeTrialFile(t, disk, data)
					})
					return steadyPower()
				}
			}
			err = reader.read(ctx)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal("expected a failed read", err, r.fault())
			}
			r.checkRemoved(t)
			if tc.name == "cancel" {
				select {
				case pid := <-launcher:
					if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
						t.Fatal("launcher still running", err)
					}
				default:
					t.Fatal("the guest never received the challenge")
				}
			}
			// Undo only the change that this test made.
			switch tc.name {
			case "changed checkout":
				writeTrialFile(t, compose, original)
				if err := os.Chtimes(compose, time.Time{}, source.ModTime()); err != nil {
					t.Fatal(err)
				}
			case "replaced source":
				if err := os.Rename(aside, disk); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(r.journal, time.Time{}, journal.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			if r.evidence(t) != before {
				t.Fatal("failed read changed the preparation")
			}
			r.checkStored(t, r.entry)
			if tc.mode == fakeStored {
				if err := r.read(t.Context()); err != nil {
					t.Fatal("source not readable after a failed read", err, r.fault())
				}
			}
		})
	}
}
