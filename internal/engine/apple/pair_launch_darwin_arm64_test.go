//go:build enginevm

package apple

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
)

// What the fake pair guest does wrong, followed by @ and the phase.
const (
	fakePairHang      = "hang"      // never answers the host
	fakePairOneJob    = "one job"   // reports one running job
	fakePairLostJob   = "lost job"  // reports one job after the first read
	fakePairUnclean   = "unclean"   // exits with an error after shutdown
	fakePairUnwritten = "unwritten" // leaves the disk as it was
	fakePairReplaced  = "replaced"  // leaves another file at the disk's name
	fakePairCrossed   = "crossed"   // answers for the other project
	fakePairStale     = "stale"     // answers an earlier challenge
	fakePairLostReply = "lost"      // exits before the first reply

	// These show up only in the idle boot.
	fakePairAwake  = "awake"  // confirms a sleep while both jobs run
	fakePairAsleep = "asleep" // confirms a wake without a second job
	fakePairForgot = "forgot" // wakes with the value of the other project
	fakePairNoWake = "nowake" // exits in place of a wake
)

// fakePairBoots has one line with the phase of each boot, in fakePairHome. A
// guest with repeated reads also leaves its process ID and one line with the
// project and the challenge of each read there.
const (
	fakePairBoots = "guest-boots"
	fakePairPIDs  = "guest-pids"
	fakePairReads = "guest-reads"
)

// The test binary also acts as the pinned launcher, as for the build status
// guest. The Go command compiles the files in the order of their names, so
// this runs before the function that takes every other phase.
func init() {
	if len(os.Args) != 3 || filepath.Base(os.Args[0]) != "launcher" || os.Args[1] != "volume" || !strings.HasPrefix(os.Args[2], "pair-") {
		return
	}
	dir := filepath.Dir(os.Args[0])
	if err := fakePairGuest(dir, os.Args[2]); err != nil {
		os.WriteFile(filepath.Join(fakePairHome(dir, os.Args[2]), fakeFault), []byte(err.Error()), 0600)
		os.Exit(3)
	}
	os.Exit(0)
}

// fakePairHome is where the fake guest leaves its notes. That is the journal for
// a trial. The private copy of a reopen goes away, so its notes stay beside it.
func fakePairHome(dir, phase string) string {
	home := filepath.Dir(dir)
	if probe.Reopens(phase) {
		home = filepath.Dir(home)
	}
	return home
}

// fakePairBundle adds the real API program to the placeholder boot files.
func fakePairBundle(t *testing.T) (bundle, kernel string) {
	t.Helper()
	bundle, kernel = fakeStatusBundle(t)
	writeTrialFile(t, filepath.Join(bundle, "api"), buildAPI(t))
	return bundle, kernel
}

// setPairFault selects what the next guests do. A kernel module is the only
// file that the test controls and that also reaches the guest.
func setPairFault(t *testing.T, kernel, fault string) {
	t.Helper()
	const module = "ext4.ko"
	data := []byte("placeholder " + module + "\n" + fault)
	writeTrialFile(t, filepath.Join(kernel, module), data)
	diskModules[module] = digest(data)
}

// fakePairJobs counts the running jobs of a fake guest. Like guest init, it
// confirms the end of a job only after a status that shows it.
type fakePairJobs struct {
	mu      sync.Mutex
	running uint32
	retired chan struct{} // waits for that status, if set
}

func (j *fakePairJobs) sample() uint32 {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.retired != nil {
		close(j.retired)
		j.retired = nil
	}
	return j.running
}

func (j *fakePairJobs) set(running uint32) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.running = running
}

func (j *fakePairJobs) retire(ctx context.Context) error {
	sampled := make(chan struct{})
	j.mu.Lock()
	j.running, j.retired = 1, sampled
	j.mu.Unlock()
	select {
	case <-sampled:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// fakePairGuest follows guest init for every boot of both pair trials and of a
// reopen. The disk has the saved generations at 4096 and the two values at 8192.
func fakePairGuest(dir, phase string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// The keys and the values may exist only inside the boot archive.
	for _, name := range []string{"boot-key", "pair", "relay"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			return errors.New("loose boot file " + name)
		}
	}
	root := filepath.Join(dir, "guest")
	if err := os.Mkdir(root, 0700); err != nil {
		return err
	}
	archive, err := os.Open(filepath.Join(dir, "initrd"))
	if err != nil {
		return err
	}
	defer archive.Close()
	unpack := exec.CommandContext(ctx, "/usr/bin/cpio", "-i", "-d")
	unpack.Dir, unpack.Stdin = root, archive
	if err := unpack.Run(); err != nil {
		return err
	}
	// Tests interrupt the boot once they see this line. An earlier one would
	// let cpio outlive the killed launcher and write into the removed directory.
	if err := appendFakeLine(filepath.Join(fakePairHome(dir, phase), fakePairBoots), []byte(phase)); err != nil {
		return err
	}
	for name := range kernelFiles(true) {
		where := root
		if name == "Image" {
			where = dir
		}
		if _, err := os.Stat(filepath.Join(where, name)); err != nil {
			return err
		}
	}
	files := map[string][]byte{}
	for _, name := range []string{"init", "phase", "boot-key", "pair", "ext4.ko"} {
		if files[name], err = os.ReadFile(filepath.Join(root, name)); err != nil {
			return err
		}
	}
	if string(files["phase"]) != phase || len(files["boot-key"]) != 32 {
		return errors.New("wrong boot files")
	}
	key, err := os.ReadFile(filepath.Join(root, "relay"))
	if probe.PairRoutes(phase) {
		if err != nil || len(key) != 32 {
			return errors.New("wrong relay key")
		}
	} else if !os.IsNotExist(err) {
		return errors.New("unexpected relay key")
	}
	if _, err := guest.LoadApplication(ctx, os.DirFS(filepath.Join(root, "application")), root); err != nil {
		return err
	}
	owners, err := probe.DecodePair(phase, files["pair"])
	if err != nil {
		return err
	}
	_, setting, _ := strings.Cut(string(files["ext4.ko"]), "\n")
	fault, when, _ := strings.Cut(setting, "@")
	// With a plus sign and a number, that many reads succeed before the fault.
	when, count, _ := strings.Cut(when, "+")
	skip, _ := strconv.Atoi(count)
	if when != phase {
		fault = ""
	}

	if probe.Warms(phase) {
		pid := []byte(strconv.Itoa(os.Getpid()))
		if err := appendFakeLine(filepath.Join(fakePairHome(dir, phase), fakePairPIDs), pid); err != nil {
			return err
		}
	}

	wire := os.NewFile(3, "host")
	conn, err := net.FileConn(wire)
	wire.Close()
	if err != nil {
		return err
	}
	defer conn.Close()
	if fault == fakePairHang {
		<-ctx.Done()
		return ctx.Err()
	}
	volume := filepath.Join(dir, "volume.img")
	values, err := mountFakePair(volume, phase, owners, fault != fakePairUnwritten)
	if err != nil {
		return err
	}

	var stream control.Stream = conn
	var link *relay.Projects
	if probe.PairRoutes(phase) {
		link, err = owners.Open(phase, conn, relay.Guest, relay.Key(key))
		if err != nil {
			return err
		}
		defer link.Close()
		stream = link
	}
	var answered atomic.Int32
	jobs := &fakePairJobs{running: 2}
	read := func(i int) error {
		return link.Respond(ctx, owners.Route(i), func(_ context.Context, token []byte) ([]byte, error) {
			defer answered.Add(1)
			fault := fault
			if int(answered.Load()) < skip {
				fault = ""
			}
			if probe.Warms(phase) {
				line := fmt.Appendf(nil, "%d:%s", i, token)
				if err := appendFakeLine(filepath.Join(fakePairHome(dir, phase), fakePairReads), line); err != nil {
					return nil, err
				}
			}
			value := values[i]
			// Like guest init, compare the digest only when a visit asks for it.
			if sha256.Sum256(value) != owners[i].Proof {
				return nil, errors.New("wrong paired application value")
			}
			switch fault {
			case fakePairLostReply:
				os.Exit(0)
			case fakePairCrossed:
				value = values[1-i]
			case fakePairStale:
				token = bytes.Repeat([]byte("0"), len(token))
			case fakePairForgot:
				if owners[i].Generation == 5 {
					value = values[1-i]
				}
			}
			return slices.Concat([]byte("api:"), token, []byte(":"), value), nil
		})
	}
	change := func(want string) error {
		return link.Respond(ctx, owners.Route(0), func(ctx context.Context, action []byte) ([]byte, error) {
			if string(action) != want {
				return nil, relay.ErrProtocol
			}
			switch {
			case want == "wake" && fault == fakePairNoWake:
				os.Exit(0)
			case want == "wake":
				// Like guest init, save the next generation before the new job.
				if err := wakeFakePair(volume, owners); err != nil {
					return nil, err
				}
				if fault != fakePairAsleep {
					jobs.set(2)
				}
			case fault != fakePairAwake:
				if err := jobs.retire(ctx); err != nil {
					return nil, err
				}
			}
			return action, nil
		})
	}
	// The order of guest init. A boot with a wake target has more turns.
	steps := []func() error{
		func() error { return read(0) },
		func() error { return read(1) },
	}
	if probe.Warms(phase) {
		steps = slices.Repeat(steps, relay.ProjectReads)
	}
	if phase == probe.PairIdle {
		steps = []func() error{
			func() error { return read(0) },
			func() error { return change("sleep") },
			func() error { return read(1) },
			func() error {
				owners[0].Generation++
				return change("wake")
			},
			func() error { return read(0) },
			func() error { return change("stop") },
		}
	}
	serve := func() error {
		for _, step := range steps {
			if err := step(); err != nil {
				return err
			}
		}
		return nil
	}
	var served chan error
	err = control.Serve(ctx, stream, control.Key(files["boot-key"]), func() control.Status {
		// The first callback follows an authenticated status request.
		if link != nil && served == nil {
			served = make(chan error, 1)
			go func() { served <- serve() }()
		}
		running := jobs.sample()
		if fault == fakePairOneJob || fault == fakePairLostJob && int(answered.Load()) > skip {
			running = 1
		}
		return control.Status{Running: running, MemoryBytes: 1 << 20}
	})
	cancel()
	if served != nil {
		// Like guest init, refuse a shutdown before the last reply.
		err = errors.Join(err, <-served)
	}
	if err != nil {
		return err
	}
	switch fault {
	case fakePairUnclean:
		return errors.New("unclean exit")
	case fakePairReplaced:
		data, err := os.ReadFile(volume)
		if err != nil {
			return err
		}
		if err := os.WriteFile(volume+".new", data, 0600); err != nil {
			return err
		}
		return os.Rename(volume+".new", volume)
	}
	return nil
}

// mountFakePair stores both values on the first boot. Later it requires the
// previous generations. Like guest init, it checks both digests before the
// first status only in the second boot. Every later boot checks one at each read.
func mountFakePair(volume, phase string, owners probe.PairDisk, write bool) (values [2][]byte, err error) {
	disk, err := os.OpenFile(volume, os.O_RDWR, 0)
	if err != nil {
		return values, err
	}
	defer func() { err = errors.Join(err, disk.Close()) }()
	previous := owners
	for i := range previous {
		previous[i].Generation--
	}
	want := fakePairRecord(previous)
	if phase == probe.PairCreate {
		want = make([]byte, len(want))
	}
	if err := checkFakePairRecord(disk, want); err != nil {
		return values, err
	}
	for i := range values {
		offset := int64(8192 + 32*i)
		values[i] = bytes.Clone(owners[i].Proof[:])
		if phase == probe.PairCreate {
			if _, err := disk.WriteAt(values[i], offset); err != nil {
				return values, err
			}
			continue
		}
		if _, err := disk.ReadAt(values[i], offset); err != nil {
			return values, err
		}
		if phase == probe.PairResume && sha256.Sum256(values[i]) != owners[i].Proof {
			return values, errors.New("disk with another value")
		}
	}
	if write {
		_, err = disk.WriteAt(fakePairRecord(owners), 4096)
	}
	return values, err
}

// wakeFakePair saves the generation that the first project gets when it wakes.
// It requires the generations of the running boot on the disk before that.
func wakeFakePair(volume string, owners probe.PairDisk) (err error) {
	disk, err := os.OpenFile(volume, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, disk.Close()) }()
	asleep := owners
	asleep[0].Generation--
	if err := checkFakePairRecord(disk, fakePairRecord(asleep)); err != nil {
		return err
	}
	_, err = disk.WriteAt(fakePairRecord(owners), 4096)
	return err
}

// fakePairRecord has the project, a volume of 4 bytes and a generation of 8
// for each slot.
func fakePairRecord(owners probe.PairDisk) []byte {
	var b []byte
	for _, owner := range owners {
		b = binary.BigEndian.AppendUint32(append(b, owner.Project[:]...), owner.Volume)
		b = binary.BigEndian.AppendUint64(b, owner.Generation)
	}
	return b
}

func checkFakePairRecord(disk *os.File, want []byte) error {
	got := make([]byte, len(want))
	if _, err := disk.ReadAt(got, 4096); err != nil {
		return err
	}
	if !bytes.Equal(got, want) {
		return errors.New("disk with other generations")
	}
	return nil
}

// fakePairDigests hashes the value of each project straight from the detached
// disk, in the order of the manifests. It also requires the projects and the
// generations of the journal on that disk. Only the fake guest writes this
// layout, so never use it on the disk of a real guest.
func fakePairDigests(t *testing.T, p preparedPair) (digests [2]string) {
	t.Helper()
	journal := p.path(0, pairState)
	store, err := recovery.OpenCommitted(journal)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	disk, err := os.Open(filepath.Join(journal, "volume.img"))
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	var owners probe.PairDisk
	for i := range owners {
		record, err := store.Load(recovery.Key{Project: p.owner(i), Volume: uint32(i + 1)})
		if err != nil {
			t.Fatal(err)
		}
		owners[i].Project, owners[i].Volume, owners[i].Generation = record.Project, record.Volume, record.Generation
	}
	if err := checkFakePairRecord(disk, fakePairRecord(owners)); err != nil {
		t.Fatal("the fake disk does not match the journal", err)
	}
	for i := range digests {
		value := make([]byte, 32)
		if _, err := disk.ReadAt(value, int64(8192+32*i)); err != nil {
			t.Fatal(err)
		}
		digests[i] = digest(value)
	}
	return digests
}

// pairOwners returns two valid slots for a phase, without a real project.
func pairOwners(generation uint64) probe.PairDisk {
	var owners probe.PairDisk
	for i := range owners {
		owners[i].Project[0] = byte(i + 1)
		owners[i].Volume = uint32(i + 1)
		owners[i].Generation = generation
		copy(owners[i].Proof[:], bytes.Repeat([]byte{'a' + byte(i)}, 32))
	}
	return owners
}

// A launch refuses anything but the phases of the two trials and of a reopen,
// each with its own generations. It checks this before it creates its boot
// directory.
func TestPairLaunchPolicy(t *testing.T) {
	serve := func(context.Context, func(context.Context, int) error) error { return nil }
	idle := func(context.Context, pairIdleGuest) error { return nil }
	warm := func(context.Context, *pairWarmGuest) error { return nil }
	advanced := pairOwners(5)
	advanced[0].Generation++
	for _, l := range []pairLaunch{
		{phase: probe.PairCreate, owners: pairOwners(2)},
		{phase: probe.PairResume, owners: pairOwners(3)},
		{phase: probe.PairHTTP, owners: pairOwners(4), serve: serve},
		{phase: probe.PairIdle, owners: pairOwners(4), idle: idle},
		{phase: probe.PairReopen, owners: pairOwners(5), serve: serve},
		{phase: probe.PairReopenIdle, owners: advanced, serve: serve},
		{phase: probe.PairWarm, owners: pairOwners(5), warm: warm},
		{phase: probe.PairWarmIdle, owners: advanced, warm: warm},
	} {
		data, err := l.payload()
		if err != nil {
			t.Fatal("refused a valid launch", l.phase, err)
		}
		if got, err := probe.DecodePair(l.phase, data); err != nil || got != l.owners {
			t.Fatal("wrong guest payload", l.phase, err)
		}
	}
	change := func(edit func(*probe.PairDisk)) probe.PairDisk {
		owners := pairOwners(2)
		edit(&owners)
		return owners
	}
	// The guest's own check of the two slots returns this error.
	_, errSlots := probe.DecodePair(probe.PairCreate, nil)
	// This directory exists, so a launch that gets past the policy fails to
	// create it. That is another error than the ones below.
	dir := physicalTemp(t)
	for name, tc := range map[string]struct {
		launch pairLaunch
		want   error
	}{
		"no phase":        {pairLaunch{owners: pairOwners(2)}, errPairLaunch},
		"later phase":     {pairLaunch{phase: probe.PairConcurrent, owners: pairOwners(5), serve: serve}, errPairLaunch},
		"wake phase":      {pairLaunch{phase: probe.PairWakeMain, owners: pairOwners(8), serve: serve}, errPairLaunch},
		"other guest":     {pairLaunch{phase: probe.CycleCreate, owners: pairOwners(2)}, errPairLaunch},
		"unserved visits": {pairLaunch{phase: probe.PairHTTP, owners: pairOwners(4)}, errPairLaunch},
		"early visits":    {pairLaunch{phase: probe.PairResume, owners: pairOwners(3), serve: serve}, errPairLaunch},
		"generation":      {pairLaunch{phase: probe.PairResume, owners: pairOwners(2)}, errSlots},
		"idle as visits":  {pairLaunch{phase: probe.PairHTTP, owners: pairOwners(4), idle: idle}, errPairLaunch},
		"visits as idle":  {pairLaunch{phase: probe.PairIdle, owners: pairOwners(4), serve: serve}, errPairLaunch},
		"both servers":    {pairLaunch{phase: probe.PairIdle, owners: pairOwners(4), serve: serve, idle: idle}, errPairLaunch},
		"unserved idle":   {pairLaunch{phase: probe.PairIdle, owners: pairOwners(4)}, errPairLaunch},
		"idle wake phase": {pairLaunch{phase: probe.PairWakeMain, owners: pairOwners(8), idle: idle}, errPairLaunch},
		"early idle":      {pairLaunch{phase: probe.PairIdle, owners: pairOwners(3), idle: idle}, errSlots},
		"late idle":       {pairLaunch{phase: probe.PairIdle, owners: pairOwners(8), idle: idle}, errSlots},
		"unserved reopen": {pairLaunch{phase: probe.PairReopen, owners: pairOwners(5)}, errPairLaunch},
		"reopen as idle":  {pairLaunch{phase: probe.PairReopenIdle, owners: advanced, idle: idle}, errPairLaunch},
		"saved plain":     {pairLaunch{phase: probe.PairReopen, owners: pairOwners(4), serve: serve}, errSlots},
		"crossed plain":   {pairLaunch{phase: probe.PairReopen, owners: advanced, serve: serve}, errSlots},
		"crossed idle":    {pairLaunch{phase: probe.PairReopenIdle, owners: pairOwners(5), serve: serve}, errSlots},
		"unserved warm":   {pairLaunch{phase: probe.PairWarm, owners: pairOwners(5)}, errPairLaunch},
		"warm as visits":  {pairLaunch{phase: probe.PairWarm, owners: pairOwners(5), serve: serve}, errPairLaunch},
		"warm as both":    {pairLaunch{phase: probe.PairWarm, owners: pairOwners(5), serve: serve, warm: warm}, errPairLaunch},
		"reopen as warm":  {pairLaunch{phase: probe.PairReopen, owners: pairOwners(5), warm: warm}, errPairLaunch},
		"trial as warm":   {pairLaunch{phase: probe.PairHTTP, owners: pairOwners(4), warm: warm}, errPairLaunch},
		"later warm":      {pairLaunch{phase: probe.PairWarm, owners: pairOwners(6), warm: warm}, errSlots},
		"crossed warm":    {pairLaunch{phase: probe.PairWarm, owners: advanced, warm: warm}, errSlots},
		"warm idle":       {pairLaunch{phase: probe.PairWarmIdle, owners: pairOwners(5), warm: warm}, errSlots},
		"order": {pairLaunch{phase: probe.PairCreate, owners: change(func(p *probe.PairDisk) {
			p[0], p[1] = p[1], p[0]
		})}, errSlots},
		"project": {pairLaunch{phase: probe.PairCreate, owners: change(func(p *probe.PairDisk) { p[1].Project = p[0].Project })}, errSlots},
		"value":   {pairLaunch{phase: probe.PairCreate, owners: change(func(p *probe.PairDisk) { p[1].Proof = p[0].Proof })}, errSlots},
	} {
		if data, err := tc.launch.payload(); !errors.Is(err, tc.want) || data != nil {
			t.Error("made a payload for an invalid launch", name, len(data), err)
		}
		if _, err := tc.launch.run(t.Context(), dir); !errors.Is(err, tc.want) {
			t.Error("expected a refusal before the boot directory", name, err)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatal("an invalid launch changed the boot path", len(entries), err)
	}
}

func TestPairedValue(t *testing.T) {
	token, value := strings.Repeat("a", 32), strings.Repeat("b", 32)
	digest := sha256.Sum256([]byte(value))
	if !pairedValue([]byte("api:"+token+":"+value), token, digest) {
		t.Fatal("refused the saved value")
	}
	for name, body := range map[string]string{
		"empty":     "",
		"no value":  "api:" + token,
		"challenge": "api:" + value + ":" + value,
		"value":     "api:" + token + ":" + token,
		"peer":      "peer:" + token + ":" + value,
		"short":     "api:" + token + ":" + value[1:],
		"long":      "api:" + token + ":" + value + "b",
	} {
		if pairedValue([]byte(body), token, digest) {
			t.Error("accepted a wrong reply", name)
		}
	}
}

// pairBoots returns the phases that reached a launcher.
func pairBoots(t *testing.T, journal string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(journal, fakePairBoots))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Fields(string(data))
}

// checkPairJournal requires both stopped records at one generation.
func checkPairJournal(t *testing.T, p preparedPair, generation uint64) {
	t.Helper()
	checkPairRecords(t, p, generation, generation)
}

// checkPairRecords requires a stopped record for each project.
func checkPairRecords(t *testing.T, p preparedPair, generations ...uint64) {
	t.Helper()
	store, err := recovery.OpenCommitted(p.path(0, pairState))
	if err != nil {
		t.Fatal("the pair journal is missing, locked or unfinished", err)
	}
	defer store.Close()
	for i := range p.apps {
		want := recovery.Record{Key: recovery.Key{Project: p.owner(i), Volume: uint32(i + 1)}, Generation: generations[i], Phase: recovery.Stopped}
		if got, err := store.Load(want.Key); err != nil || got != want {
			t.Fatal("wrong pair record", i, got.Generation, got.Phase, err)
		}
	}
}
