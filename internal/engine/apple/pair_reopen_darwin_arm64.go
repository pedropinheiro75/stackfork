package apple

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
)

var (
	// ErrPairNotReopened reports a reopen, a verification, a serve or a warm
	// session without a confirmed result.
	// The call changed nothing, so the caller can correct the cause and repeat it.
	ErrPairNotReopened = errors.New("saved guest pair not reopened")

	// ErrPairChanged reports a checkout or a saved file that changed while the
	// helper ran. The helper never writes to them.
	ErrPairChanged = errors.New("saved guest pair changed during a reopen")

	errPairEvidence = errors.New("no matching finished guest pair")
	errPairVisits   = errors.New("invalid number of guest pair visits")
)

// pairVisitsMax bounds the boots of one serve. All of them share the time of one
// call, so it does not promise that this many fit.
const pairVisitsMax = 4

// ParsePairVisits accepts only one ASCII digit in the range of a serve.
func ParsePairVisits(value string) (int, error) {
	visits, err := ParseStatusVisits(value)
	if err != nil || checkPairVisits(visits) != nil {
		return 0, errPairVisits
	}
	return visits, nil
}

func checkPairVisits(visits int) error {
	if visits < 1 || visits > pairVisitsMax {
		return errPairVisits
	}
	return nil
}

// PairServed is the last line of a successful serve of this many visits.
func PairServed(visits int) string {
	return "both saved values verified on " + StatusVisits(visits)
}

// PairWarmed is the last line of a successful warm session of this many visits.
// It differs from every other last line, because its replies came before the end
// of a guest.
func PairWarmed(visits int) string { return PairServed(visits) + " in a warm session" }

// The files of the journal, next to one record for each volume and the disk.
const (
	pairClaimFile   = "claim"
	pairReceiptFile = "verified.json"

	// The idle trial has another name, so nobody can take one for the other.
	pairIdleReceiptFile = "idle-verified.json"

	pairDiskFile = "volume.img"
	pairDiskSize = 32 << 20
)

// pairReceipt is the last file of a finished trial. It says that the guest
// returned both values after the disk was detached twice, and that it then
// released this disk. It never spells out a value.
type pairReceipt struct {
	Version    int       `json:"version"`
	Manifests  [2]string `json:"manifest_sha256"`
	Values     [2]string `json:"value_sha256"`
	DiskSize   int64     `json:"disk_size"`
	DiskSHA256 string    `json:"disk_sha256"`
}

// pairIdleReceipt also has the last generation of each project. The first one
// slept and woke once in the third boot. The second one kept its generation.
type pairIdleReceipt struct {
	pairReceipt
	Generations [2]uint64 `json:"generations"`
}

// receipt describes one detached disk. A reopen builds the same value from the
// files that it finds.
func (p preparedPair) receipt(idle bool, generations [2]uint64, values [2][32]byte, disk recovery.Disk) any {
	receipt := pairReceipt{Version: 1, DiskSize: disk.Size, DiskSHA256: hex.EncodeToString(disk.SHA256[:])}
	for i, app := range p.apps {
		receipt.Manifests[i] = app.manifestHash
		receipt.Values[i] = hex.EncodeToString(values[i][:])
	}
	if idle {
		return pairIdleReceipt{pairReceipt: receipt, Generations: generations}
	}
	return receipt
}

// claimText is the text of both claims of one trial.
func (p preparedPair) claimText(token string) string {
	return fmt.Sprintf("stackfork/pair-claim/v1\n%s\n%s\n%s\n", p.apps[0].manifestHash, p.apps[1].manifestHash, token)
}

// pairGenerations returns the generations that a finished trial leaves in the
// journal and on the disk.
func pairGenerations(idle bool) [2]uint64 {
	if idle {
		return [2]uint64{5, 4}
	}
	return [2]uint64{4, 4}
}

// pairJournal lists the files of a finished trial in the order of ReadDir.
func pairJournal(idle bool) []string {
	receipt := pairReceiptFile
	if idle {
		receipt = pairIdleReceiptFile
	}
	return []string{pairClaimFile, receipt, "volume-00000001", "volume-00000002", pairDiskFile}
}

// pairSource is one finished trial of either form. A save leaves the plain one.
// It holds the journal lock until close. It only reads, and nobody may ever
// attach its disk.
type pairSource struct {
	pair  preparedPair
	store *recovery.Store
	saved savedPair
}

// savedPair identifies everything that a finished trial saved.
type savedPair struct {
	idle   bool
	files  string // the identity of every file and directory
	claim  string
	values [2][32]byte // only the digests
	disk   recovery.Disk
}

// openPairSource checks every saved file before it returns. OpenCommitted keeps
// a pending update as evidence and refuses it.
func openPairSource(ctx context.Context, p preparedPair) (_ *pairSource, result error) {
	store, err := recovery.OpenCommitted(p.path(0, pairState))
	if err != nil {
		return nil, err
	}
	defer func() {
		if result != nil {
			result = errors.Join(result, store.Close())
		}
	}()
	saved, err := p.inspectSaved(ctx, store)
	if err != nil {
		return nil, err
	}
	if err := p.current(); err != nil {
		return nil, err
	}
	return &pairSource{pair: p, store: store, saved: saved}, nil
}

func (s *pairSource) close() error { return s.store.Close() }

// check requires the same files, bytes and preparations as at the start.
func (s *pairSource) check(ctx context.Context) error {
	now, err := s.pair.inspectSaved(ctx, s.store)
	if err != nil {
		return err
	}
	if now != s.saved {
		return errPairEvidence
	}
	if err := s.pair.current(); err != nil {
		return err
	}
	return ctx.Err()
}

// unchanged also works after close. It hashes no disk and takes no lock,
// because another reader may already have it.
func (s *pairSource) unchanged() bool {
	files, err := s.pair.savedFiles(s.saved.idle)
	return err == nil && files == s.saved.files && s.pair.current() == nil
}

// inspectSaved accepts only the complete files of one finished trial for these
// two preparations in this order. The caller holds the journal lock.
func (p preparedPair) inspectSaved(ctx context.Context, store *recovery.Store) (savedPair, error) {
	journal := p.path(0, pairState)
	saved := savedPair{idle: !holdsNames(journal, pairJournal(false)...)}
	var err error
	if saved.files, err = p.savedFiles(saved.idle); err != nil {
		return savedPair{}, err
	}
	generations := pairGenerations(saved.idle)
	for i, generation := range generations {
		want := recovery.Record{
			Key:        recovery.Key{Project: p.owner(i), Volume: uint32(i + 1)},
			Generation: generation, Phase: recovery.Stopped,
		}
		if got, err := store.Load(want.Key); err != nil || got != want {
			return savedPair{}, errors.Join(errPairEvidence, err)
		}
	}
	if saved.claim, err = p.readClaim(); err != nil {
		return savedPair{}, err
	}
	saved.disk, err = recovery.InspectDisk(ctx, filepath.Join(journal, pairDiskFile))
	if err != nil {
		return savedPair{}, err
	}
	if saved.disk.Size != pairDiskSize {
		return savedPair{}, errPairEvidence
	}
	if saved.values, err = p.readReceipt(saved.idle, generations, saved.disk); err != nil {
		return savedPair{}, err
	}
	// The checks above used names. Require the same files behind them.
	if again, err := p.savedFiles(saved.idle); err != nil || again != saved.files {
		return savedPair{}, errPairEvidence
	}
	return saved, nil
}

// readClaim requires the same claim on both preparations, with their manifests
// in this order and one trial token.
func (p preparedPair) readClaim() (string, error) {
	first, err := trialFile(filepath.Join(p.path(0, pairState), pairClaimFile), true)
	if err != nil {
		return "", err
	}
	second, err := trialFile(p.path(1, pairState), true)
	if err != nil {
		return "", err
	}
	lines := strings.Split(string(first), "\n")
	if len(lines) != 5 || !bytes.Equal(first, second) {
		return "", errPairEvidence
	}
	token := lines[3]
	raw, err := hex.DecodeString(token)
	if err != nil || len(raw) != 16 || hex.EncodeToString(raw) != token || string(first) != p.claimText(token) {
		return "", errPairEvidence
	}
	return string(first), nil
}

// readReceipt returns the two value digests of the only valid receipt for this
// disk. Every other field follows from the other files.
func (p preparedPair) readReceipt(idle bool, generations [2]uint64, disk recovery.Disk) ([2][32]byte, error) {
	var none, values [2][32]byte
	data, err := trialFile(filepath.Join(p.path(0, pairState), pairJournal(idle)[1]), true)
	if err != nil {
		return none, err
	}
	var got pairReceipt
	if json.Unmarshal(data, &got) != nil {
		return none, errPairEvidence
	}
	for i, value := range got.Values {
		raw, err := hex.DecodeString(value)
		if err != nil || len(raw) != 32 {
			return none, errPairEvidence
		}
		values[i] = [32]byte(raw)
	}
	if values[0] == [32]byte{} || values[1] == [32]byte{} || values[0] == values[1] {
		return none, errPairEvidence
	}
	// Require WritePrivate's encoding, including its final newline.
	want, err := json.MarshalIndent(p.receipt(idle, generations, values, disk), "", "  ")
	if err != nil || !bytes.Equal(data, append(want, '\n')) {
		return none, errPairEvidence
	}
	return values, nil
}

// savedFiles identifies both state directories and everything in them. It
// refuses any other entry, such as boot files or an unfinished update, and a
// disk of another size. It reads no file.
func (p preparedPair) savedFiles(idle bool) (string, error) {
	journal := p.path(0, pairState)
	names := pairJournal(idle)
	if !p.holds(pairState) || !holdsNames(journal, names...) {
		return "", errPairEvidence
	}
	dirs := []string{p.inputs[0].State, p.path(0, ""), journal, p.inputs[1].State, p.path(1, "")}
	paths := slices.Clone(dirs)
	for i := range p.apps {
		paths = append(paths, p.path(i, "compose.json"), p.path(i, "manifest.json"))
	}
	paths = append(paths, p.path(1, pairState))
	for _, name := range names {
		paths = append(paths, filepath.Join(journal, name))
	}
	var files strings.Builder
	for i, path := range paths {
		info, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		st := info.Sys().(*syscall.Stat_t)
		// Everything belongs to this account alone. A second link to a file
		// could still belong to a launcher.
		private := info.Mode() == os.ModeDir|0700
		if i >= len(dirs) {
			private = info.Mode() == 0600 && st.Nlink == 1
		}
		if !private || st.Uid != uint32(os.Geteuid()) {
			return "", errPairEvidence
		}
		// A sparse image can have any size. Refuse it before a caller hashes it.
		if path == filepath.Join(journal, pairDiskFile) && st.Size != pairDiskSize {
			return "", errPairEvidence
		}
		// Leave out the access time, which a read may change.
		fmt.Fprintln(&files, st.Dev, st.Ino, st.Size, st.Mtimespec.Sec, st.Mtimespec.Nsec)
	}
	return files.String(), nil
}

// RunPairReopen asks a private copy of the pinned helper to verify both values
// of a finished trial again. The pair can come from RunPair, RunPairIdle or
// RunPairSave, in the same order. The rules of RunPair for the digest and for
// out apply, and both saved ports must be free. The child makes every check
// again. It boots one new guest on its own copy of the disk and attaches nothing
// else.
//
// It writes both private URLs to out in one Write, first the one of the first
// checkout, and then waits for one visit to each in that order. It writes no URL
// if a checkout or a saved file changed before that. It writes the last line
// only after the helper confirmed both values, shut the guest down, removed its
// copy of the disk and exited, and after one more check for a change.
//
// Neither process writes to the checkouts or to the saved files, whatever the
// result. Every call reads the same snapshot, so a call can follow another one.
// Only one of them can hold the journal at a time.
//
// A nil error means that out got everything. ErrPairCleanup and
// ErrPairUnprinted mean that both values were verified. ErrPairNotReopened
// confirms nothing and leaves the pair usable. ErrPairChanged means that
// something else changed a checkout or a saved file during the call.
// ErrPairLeftover can join either of them. The helper has exited in every case.
func RunPairReopen(ctx context.Context, inputs [2]PairInput, bundle string, pin [32]byte, boot string, out io.Writer) error {
	c := newPairCommand(false)
	c.reopen = true
	c.stage = stageProbe // a reopen needs no blank disk
	return c.confirm(ctx, inputs, bundle, pin, boot, out)
}

// RunPairVerify is RunPairReopen for ServePairVerify. It writes no URL and waits
// for no visit, so the only output is the last line, with the same conditions. A
// caller that lost the result of a trial can use it to check whether the pair is
// finished. It cannot tell which call finished the pair, and no result allows
// another trial on either preparation.
//
// Only a nil error confirms anything. If the helper succeeded but its copy stays or
// the line was not written, the error is the one of any other failure:
// ErrPairNotReopened, with ErrPairLeftover for the copy. It never matches
// ErrPairCleanup or ErrPairUnprinted. The line can still come out after an error and
// then confirms nothing. After an error only this call may be repeated.
func RunPairVerify(ctx context.Context, inputs [2]PairInput, bundle string, pin [32]byte, boot string, out io.Writer) error {
	c := newPairCommand(false)
	c.reopen, c.verify = true, true
	c.stage = stageProbe // as for a reopen
	return c.confirm(ctx, inputs, bundle, pin, boot, out)
}

// RunPairServe is RunPairReopen for ServePairDemand. The helper starts no guest
// before a visit. The two URLs take this many visits together, from one to four,
// in any order. Each visit gets its reply after a new guest verified both values
// on a new copy and shut down. The last line names the number of visits, so a
// helper that served another number fails the call.
func RunPairServe(ctx context.Context, inputs [2]PairInput, bundle string, pin [32]byte, boot string, visits int, out io.Writer) error {
	if checkPairVisits(visits) != nil {
		return ErrPairNotReopened
	}
	c := newPairCommand(false)
	c.reopen, c.turns = true, visits
	c.stage = stageProbe // as for a reopen
	return c.confirm(ctx, inputs, bundle, pin, boot, out)
}

// RunPairWarm is RunPairServe for ServePairWarm. A visit that comes soon after a
// reply can get the guest of that one, so a reply confirms no shutdown. The last
// line does, for every guest, and it differs from the one of RunPairServe. The
// helper has another command for this too, so an older one refuses it.
func RunPairWarm(ctx context.Context, inputs [2]PairInput, bundle string, pin [32]byte, boot string, visits int, out io.Writer) error {
	if checkPairVisits(visits) != nil {
		return ErrPairNotReopened
	}
	c := newPairCommand(false)
	c.reopen, c.turns, c.warm = true, visits, true
	c.stage = stageProbe // as for a reopen
	return c.confirm(ctx, inputs, bundle, pin, boot, out)
}
