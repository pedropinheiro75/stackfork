//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/buildstatus"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/ports"
)

// statusTrial is one disposable checkout with a fresh preparation.
type statusTrial struct {
	root, base, project, journal string
	port                         int
}

func physicalTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("cannot resolve the temporary test directory")
	}
	return dir
}

func writeTrialFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal("cannot write the test file")
	}
}

func newStatusTrial(t *testing.T) statusTrial {
	t.Helper()
	root := filepath.Join(physicalTemp(t), "checkout")
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("../composeplan/testdata/status/compose.yaml")
	if err != nil {
		t.Fatal(err)
	}
	writeTrialFile(t, filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"))
	writeTrialFile(t, filepath.Join(root, "compose.yaml"), source)
	return prepareStatusTrial(t, root)
}

func prepareStatusTrial(t *testing.T, root string) statusTrial {
	t.Helper()
	base, err := PrepareStatusSample(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	port, err := CheckPreparedStatus(root, base)
	if err != nil {
		t.Fatal(err)
	}
	project, err := identity.ProjectName(root, "main")
	if err != nil {
		t.Fatal(err)
	}
	return statusTrial{root: root, base: base, project: project, port: port, journal: filepath.Join(base, project, statusJournal)}
}

// tree describes the checkout and all state, including the bytes, mode
// and modification time of each file.
func (s statusTrial) tree(t *testing.T) string {
	t.Helper()
	var out strings.Builder
	for _, dir := range []string{s.root, s.base} {
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			fmt.Fprint(&out, path, info.Mode(), info.Size(), info.ModTime().UnixNano())
			if info.Mode().IsRegular() {
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				fmt.Fprint(&out, digest(data))
			}
			fmt.Fprintln(&out)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out.String()
}

func (s statusTrial) unclaimed(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(s.journal); !os.IsNotExist(err) {
		t.Fatal("refusal claimed the preparation", err)
	}
}

// checkClosed requires a stopped journal, a free port and no boot files.
func (s statusTrial) checkClosed(t *testing.T) {
	t.Helper()
	if ports.Listening(s.port) || ports.Bound(s.port) {
		t.Fatal("port still held after exit")
	}
	if _, err := os.Lstat(filepath.Join(s.journal, "boot")); !os.IsNotExist(err) {
		t.Fatal("boot files after exit", err)
	}
	p, err := readPreparedStatus(s.root, s.base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := recovery.OpenCommitted(s.journal)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	want := recovery.Record{Key: recovery.Key{Project: p.owner(), Volume: 1}, Generation: 2, Phase: recovery.Stopped}
	if got, err := store.Load(want.Key); err != nil || got != want {
		t.Fatal("wrong journal after exit", got, err)
	}
}

func (s statusTrial) checkUnfinished(t *testing.T) {
	t.Helper()
	s.checkClosed(t)
	if _, err := os.Lstat(filepath.Join(s.journal, statusReceiptFile)); !os.IsNotExist(err) {
		t.Fatal("unfinished attempt has a receipt", err)
	}
	if _, err := os.Lstat(filepath.Join(s.journal, "volume.img")); err != nil {
		t.Fatal("unfinished attempt lost its disk", err)
	}
}

// checkStored compares the receipt with the preparation, the claim and
// the detached disk.
func (s statusTrial) checkStored(t *testing.T, entry string) recovery.Disk {
	t.Helper()
	s.checkClosed(t)
	files, err := os.ReadDir(s.journal)
	if err != nil || len(files) != 3 {
		t.Fatal("unexpected files after a stored record", files, err)
	}
	data, err := os.ReadFile(filepath.Join(s.journal, statusReceiptFile))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(entry)) {
		t.Fatal("receipt spells out the record")
	}
	var got statusReceipt
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	p, err := readPreparedStatus(s.root, s.base)
	if err != nil {
		t.Fatal(err)
	}
	record, err := buildstatus.ParseRecord(entry)
	if err != nil {
		t.Fatal(err)
	}
	session, err := newStatusSession("status:create", p.owner(), record)
	if err != nil {
		t.Fatal(err)
	}
	disk, err := recovery.InspectDisk(t.Context(), filepath.Join(s.journal, "volume.img"))
	if err != nil {
		t.Fatal(err)
	}
	id := session.identity()
	want := statusReceipt{
		Version: 1, Manifest: p.manifestHash, Identity: hex.EncodeToString(id[:]),
		DiskSize: 32 << 20, DiskSHA256: hex.EncodeToString(disk.SHA256[:]),
	}
	if got != want {
		t.Fatalf("wrong receipt: %+v", got)
	}
	return disk
}

// statusEntry encodes a claim whose build number selects the behavior of
// the fake guest.
func statusEntry(t *testing.T, build uint32) string {
	t.Helper()
	entry, err := buildstatus.Record{Revision: "0f1e2d3c4b5a", Build: build, Result: "failed"}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	return entry
}

func steadyPower() (powerState, error) { return powerState{"sleep", "wake"}, nil }

// createStatus holds the real port, as the command does.
func createStatus(ctx context.Context, root, base, bundle, kernel, entry string, power func() (powerState, error)) error {
	return createStatusWith(ctx, root, base, bundle, kernel, entry, power, reserveStatus)
}

func TestStatusCreateRefusals(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	s := newStatusTrial(t)
	entry := statusEntry(t, fakeStored)
	refuse := func(name, root, base, kernel, entry string) {
		t.Helper()
		before := s.tree(t)
		err := createStatus(t.Context(), root, base, bundle, kernel, entry, steadyPower)
		if err == nil || errors.Is(err, ErrStatusAttempt) {
			t.Fatal("expected a refusal before the claim", name, err)
		}
		s.unclaimed(t)
		if s.tree(t) != before {
			t.Fatal("refusal changed the preparation", name)
		}
	}

	for name, bad := range map[string]string{
		"empty":     "",
		"newline":   entry + "\n",
		"truncated": entry[:31],
		"upper":     strings.ToUpper(entry),
		"repeated":  entry + entry,
		"version":   "02" + entry[2:],
		"result":    entry[:2] + "03" + entry[4:],
		"revision":  entry[:4] + "000000000000" + entry[16:],
		"build":     entry[:16] + "00000000" + entry[24:],
		"reserved":  entry[:31] + "1",
	} {
		refuse("record "+name, s.root, s.base, kernel, bad)
	}

	links := physicalTemp(t)
	for name, target := range map[string]string{"root": s.root, "state": s.base, "kernel": kernel} {
		if err := os.Symlink(target, filepath.Join(links, name)); err != nil {
			t.Fatal(err)
		}
	}
	refuse("linked root", filepath.Join(links, "root"), s.base, kernel, entry)
	refuse("linked state", s.root, filepath.Join(links, "state"), kernel, entry)
	refuse("linked kernel", s.root, s.base, filepath.Join(links, "kernel"), entry)
	refuse("missing kernel", s.root, s.base, "", entry)
	refuse("relative state", s.root, "state", kernel, entry)
	refuse("unclean state", s.root, s.base+"/", kernel, entry)
	refuse("project directory", s.root, filepath.Join(s.base, s.project), kernel, entry)

	for _, dir := range []string{s.base, filepath.Join(s.base, s.project)} {
		if err := os.Chmod(dir, 0750); err != nil {
			t.Fatal(err)
		}
		refuse("shared directory", s.root, s.base, kernel, entry)
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}

	head, source := filepath.Join(s.root, ".git", "HEAD"), filepath.Join(s.root, "compose.yaml")
	manifest := filepath.Join(s.base, s.project, "manifest.json")
	for _, path := range []string{
		head, source, manifest, filepath.Join(s.base, s.project, "compose.json"),
		filepath.Join(bundle, "status"), filepath.Join(bundle, "init"), filepath.Join(bundle, "launcher"),
		filepath.Join(bundle, "blank.img"), filepath.Join(kernel, "Image"), filepath.Join(kernel, "ext4.ko"),
	} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		changed := bytes.Clone(data)
		changed[len(changed)/2] ^= 1
		writeTrialFile(t, path, changed)
		refuse("changed "+path, s.root, s.base, kernel, entry)
		writeTrialFile(t, path, data)
		if err := os.Rename(path, path+".saved"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path+".saved", path); err != nil {
			t.Fatal(err)
		}
		refuse("linked "+path, s.root, s.base, kernel, entry)
		if err := os.Rename(path+".saved", path); err != nil {
			t.Fatal(err)
		}
	}

	stopped, cancel := context.WithCancel(t.Context())
	cancel()
	if err := createStatus(stopped, s.root, s.base, bundle, kernel, entry, steadyPower); !errors.Is(err, context.Canceled) || errors.Is(err, ErrStatusAttempt) {
		t.Fatal("expected cancellation before the claim", err)
	}
	s.unclaimed(t)

	// None of the refusals used up the preparation.
	if err := createStatus(t.Context(), s.root, s.base, bundle, kernel, entry, steadyPower); err != nil {
		t.Fatal(err, guestFault(s))
	}
	s.checkStored(t, entry)

	busy := newStatusTrial(t)
	held, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", busy.port))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := createStatus(t.Context(), busy.root, busy.base, bundle, kernel, entry, steadyPower); err == nil || errors.Is(err, ErrStatusAttempt) {
		t.Fatal("expected a busy port refusal", err)
	}
	busy.unclaimed(t)
}

// Another valid preparation of the same checkout must not replace the one
// already checked, and its disk must get a different owner.
func TestStatusCreateIdentity(t *testing.T) {
	s := newStatusTrial(t)
	p, err := readPreparedStatus(s.root, s.base)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.current(s.root, s.base); err != nil {
		t.Fatal(err)
	}
	held, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", s.port))
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	other := prepareStatusTrial(t, s.root)
	next, err := readPreparedStatus(other.root, other.base)
	if err != nil {
		t.Fatal(err)
	}
	if other.port == s.port || p.owner() == next.owner() || p.owner() == ([32]byte{}) {
		t.Fatal("separate allocations share an owner")
	}
	for _, name := range []string{"manifest.json", "compose.json"} {
		data, err := os.ReadFile(filepath.Join(other.base, other.project, name))
		if err != nil {
			t.Fatal(err)
		}
		writeTrialFile(t, filepath.Join(s.base, s.project, name), data)
	}
	if _, err := CheckPreparedStatus(s.root, s.base); err != nil {
		t.Fatal("the swap needs a valid preparation", err)
	}
	if err := p.current(s.root, s.base); !errors.Is(err, composeplan.ErrIdentity) {
		t.Fatal("accepted a swapped preparation", err)
	}
}

func TestStatusCreateOnce(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	s := newStatusTrial(t)
	entry := statusEntry(t, fakeStored)
	// Both callers have a valid record and checkout. Only one may boot.
	results := make(chan error, 2)
	for range 2 {
		go func() {
			results <- createStatus(t.Context(), s.root, s.base, bundle, kernel, entry, steadyPower)
		}()
	}
	won, lost := <-results, <-results
	if won != nil {
		won, lost = lost, won
	}
	if won != nil || lost == nil || errors.Is(lost, ErrStatusAttempt) {
		t.Fatal("expected one attempt and one refusal", won, lost, guestFault(s))
	}
	s.checkStored(t, entry)
	before := s.tree(t)
	for _, again := range []string{entry, statusRecord} {
		if err := createStatus(t.Context(), s.root, s.base, bundle, kernel, again, steadyPower); !errors.Is(err, errStatusClaimed) {
			t.Fatal("expected a used preparation", err)
		}
	}
	if s.tree(t) != before {
		t.Fatal("refused attempt changed the stored state")
	}

	// An empty directory is still a claim, for example after a crash.
	empty := newStatusTrial(t)
	if err := os.Mkdir(empty.journal, 0700); err != nil {
		t.Fatal(err)
	}
	if err := createStatus(t.Context(), empty.root, empty.base, bundle, kernel, entry, steadyPower); !errors.Is(err, errStatusClaimed) {
		t.Fatal("reused an interrupted claim", err)
	}
}

// Every case fails after the claim. The preparation must stay closed even
// though the inputs are still valid.
func TestStatusCreateUnfinished(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	for _, tc := range []struct {
		name  string
		build uint32
	}{
		{"cancel", fakeSilent},
		{"suspend", fakeStored},
		{"changed", fakeStored},
		{"lost reply", fakeLost},
		{"other record", fakeOther},
		{"extra job", fakeExtraJob},
		{"unclean exit", fakeUnclean},
		{"unwritten disk", fakeUnwritten},
		{"replaced disk", fakeReplaced},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStatusTrial(t)
			entry := statusEntry(t, tc.build)
			received := filepath.Join(s.journal, "boot", fakeReceived)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var want error
			power := steadyPower
			switch tc.name {
			case "cancel":
				want = context.Canceled
				go func() {
					// The guest has the write but has not replied.
					for ctx.Err() == nil {
						if _, err := os.Lstat(received); err == nil {
							if phase := journalPhase(s); phase != recovery.Ready {
								t.Error("write sent before the journal was ready", phase)
							}
							cancel()
							return
						}
						time.Sleep(5 * time.Millisecond)
					}
				}()
			case "suspend":
				// The Mac stays awake. Only the sampled time changes.
				power = func() (powerState, error) {
					state, err := steadyPower()
					if _, missing := os.Lstat(received); missing == nil {
						state.wake = "later"
					}
					return state, err
				}
			case "changed":
				// The first sample comes after the claim and before launch.
				want = composeplan.ErrIdentity
				power = func() (powerState, error) {
					writeTrialFile(t, filepath.Join(s.root, "compose.yaml"), []byte("services: {}\n"))
					return steadyPower()
				}
			case "other record":
				want = errStatusReply
			case "extra job":
				want = errStatusJob
			case "unwritten disk", "replaced disk":
				want = recovery.ErrInvalid
			}
			source, err := os.ReadFile(filepath.Join(s.root, "compose.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			err = createStatus(ctx, s.root, s.base, bundle, kernel, entry, power)
			if !errors.Is(err, ErrStatusAttempt) || want != nil && !errors.Is(err, want) {
				t.Fatal("expected an unfinished attempt", err, guestFault(s))
			}
			writeTrialFile(t, filepath.Join(s.root, "compose.yaml"), source)
			s.checkUnfinished(t)
			before := s.tree(t)
			again := createStatus(t.Context(), s.root, s.base, bundle, kernel, statusEntry(t, fakeStored), steadyPower)
			if !errors.Is(again, errStatusClaimed) || errors.Is(again, ErrStatusAttempt) {
				t.Fatal("expected a closed preparation", again)
			}
			if s.tree(t) != before {
				t.Fatal("refused attempt changed the evidence")
			}
		})
	}
}

// testPort holds a real reservation and reports the failures that a test
// selects.
type testPort struct {
	statusPort
	journal             string
	lost                chan error // fails the listener before Close
	lateWait, lateClose error      // reported once the listener has closed
	closes              int
	waited, early       bool
}

func (p *testPort) Wait() error {
	defer func() { p.waited = true }()
	stopped := make(chan error, 1)
	go func() { stopped <- p.statusPort.Wait() }()
	select {
	case err := <-p.lost:
		return err
	case err := <-stopped:
		return errors.Join(err, p.lateWait)
	}
}

func (p *testPort) Close(ctx context.Context) error {
	p.closes++
	for _, name := range []string{"boot", statusReceiptFile} {
		if _, err := os.Lstat(filepath.Join(p.journal, name)); !os.IsNotExist(err) {
			p.early = true
		}
	}
	return errors.Join(p.statusPort.Close(ctx), p.lateClose)
}

// The port must outlast the launcher and close cleanly before the receipt.
func TestStatusCreateReservation(t *testing.T) {
	bundle, kernel := fakeStatusBundle(t)
	errLost := errors.New("reservation lost")
	for _, tc := range []struct {
		name                string
		build               uint32
		lateWait, lateClose error
	}{
		{name: "setup", build: fakeSilent},
		{name: "boot", build: fakeSilent},
		{name: "late wait", build: fakeStored, lateWait: errLost},
		{name: "late close", build: fakeStored, lateClose: errLost},
		{name: "clean close", build: fakeStored},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStatusTrial(t)
			entry := statusEntry(t, tc.build)
			port := &testPort{journal: s.journal, lost: make(chan error, 1), lateWait: tc.lateWait, lateClose: tc.lateClose}
			reserve := func(service forward.Service, number int) (statusPort, error) {
				var err error
				port.statusPort, err = reserveStatus(service, number)
				return port, err
			}
			power := steadyPower
			launcher := make(chan int, 1)
			switch tc.name {
			case "setup":
				// The first sample comes after the claim and before launch.
				power = func() (powerState, error) {
					select {
					case port.lost <- errLost:
					default:
					}
					return steadyPower()
				}
			case "boot":
				go func() {
					// The guest has the write but has not replied.
					for t.Context().Err() == nil {
						data, _ := os.ReadFile(filepath.Join(s.journal, "boot", fakeReceived))
						if pid, err := strconv.Atoi(string(data)); err == nil {
							launcher <- pid
							port.lost <- errLost
							return
						}
						time.Sleep(5 * time.Millisecond)
					}
				}()
			}
			err := createStatusWith(t.Context(), s.root, s.base, bundle, kernel, entry, power, reserve)
			if port.closes != 1 || !port.waited || port.early {
				t.Fatal("wrong reservation lifetime", port.closes, port.waited, port.early, err, guestFault(s))
			}
			if tc.name == "clean close" {
				if err != nil {
					t.Fatal(err, guestFault(s))
				}
				s.checkStored(t, entry)
			} else {
				// The silent guest exits by itself after a while. Only an
				// interrupted boot reports the cancellation.
				interrupted := tc.build == fakeSilent
				if !errors.Is(err, ErrStatusAttempt) || !errors.Is(err, errLost) || errors.Is(err, context.Canceled) != interrupted {
					t.Fatal("expected a lost reservation", err, guestFault(s))
				}
				s.checkUnfinished(t)
			}
			if tc.name == "boot" {
				select {
				case pid := <-launcher:
					if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
						t.Fatal("launcher still running", err)
					}
				default:
					t.Fatal("the guest never received the write")
				}
			}
			before := s.tree(t)
			again := createStatus(t.Context(), s.root, s.base, bundle, kernel, statusEntry(t, fakeStored), steadyPower)
			if !errors.Is(again, errStatusClaimed) || errors.Is(again, ErrStatusAttempt) {
				t.Fatal("expected a closed preparation", again)
			}
			if s.tree(t) != before {
				t.Fatal("refused attempt changed the evidence")
			}
		})
	}
}

// journalPhase reads the record beside the owner's lock.
func journalPhase(s statusTrial) recovery.Phase {
	data, err := os.ReadFile(filepath.Join(s.journal, "volume-00000001"))
	var record recovery.Record
	if err != nil || len(data) < 4 {
		return 0
	}
	if _, err := binary.Decode(data[4:], binary.BigEndian, &record); err != nil {
		return 0
	}
	return record.Phase
}
