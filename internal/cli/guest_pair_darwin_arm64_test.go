package cli

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

const guestPairLine = "both saved values verified on a private copy\n"

// guestPairReaderSource is a verification or a reopen that always gets as far as
// its last line. Files beside the boot inputs have the URLs of a reopen and what
// goes wrong. It starts no VM.
const guestPairReaderSource = `//go:build enginevm

package main

import (
	"os"
	"path/filepath"
	"strings"
)

func main() {
	// The arguments are VERB -boot-inputs DIR ROOT_A STATE_A ROOT_B STATE_B.
	if len(os.Args) != 8 {
		os.Exit(2)
	}
	dir, _ := os.Getwd()
	os.WriteFile(filepath.Join(os.Args[3], "seen"), []byte(dir), 0600)
	fault, _ := os.ReadFile(filepath.Join(os.Args[3], "fault"))
	if strings.Contains(string(fault), "kept") {
		os.Chmod(dir, 0500)
	}
	switch os.Args[1] {
	case "pair-verify-owned":
	case "pair-reopen-owned":
		urls, _ := os.ReadFile(filepath.Join(os.Args[3], "urls"))
		os.Stdout.Write(urls)
	default:
		os.Exit(2)
	}
	os.Stdout.WriteString("both saved values verified on a private copy\n")
	if strings.Contains(string(fault), "failed") {
		os.Exit(1)
	}
}
`

// finish writes the files of a finished save. The disk is empty, because only a
// guest would look into it.
func (p *guestPairSample) finish(t *testing.T) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const size = 32 << 20
	receipt := struct {
		Version    int       `json:"version"`
		Manifests  [2]string `json:"manifest_sha256"`
		Values     [2]string `json:"value_sha256"`
		DiskSize   int64     `json:"disk_size"`
		DiskSHA256 string    `json:"disk_sha256"`
	}{Version: 1, DiskSize: size, DiskSHA256: fmt.Sprintf("%x", sha256.Sum256(make([]byte, size)))}
	var dirs [2]string
	var owners [2][32]byte
	for i, root := range p.roots {
		project, err := identity.ProjectName(root, "main")
		must(err)
		dirs[i], owners[i] = filepath.Join(p.states[i], project), sha256.Sum256([]byte(project))
		manifest, err := os.ReadFile(filepath.Join(dirs[i], "manifest.json"))
		must(err)
		receipt.Manifests[i] = fmt.Sprintf("%x", sha256.Sum256(manifest))
		receipt.Values[i] = fmt.Sprintf("%x", sha256.Sum256([]byte{byte(i)}))
	}

	journal := filepath.Join(dirs[0], "guest-pair")
	must(os.Mkdir(journal, 0700))
	claim := fmt.Sprintf("stackfork/pair-claim/v1\n%s\n%s\n%s\n", receipt.Manifests[0], receipt.Manifests[1], strings.Repeat("0f", 16))
	writeGuestFile(t, filepath.Join(journal, "claim"), []byte(claim))
	writeGuestFile(t, filepath.Join(dirs[1], "guest-pair"), []byte(claim))
	store, err := recovery.Open(journal)
	must(err)
	for i, owner := range owners {
		record, err := store.Create(recovery.Key{Project: owner, Volume: uint32(i + 1)})
		must(err)
		for record.Generation < 4 {
			for _, phase := range []recovery.Phase{recovery.Starting, recovery.Ready, recovery.Stopped} {
				record, err = store.Update(record, phase)
				must(err)
			}
		}
	}
	must(store.Close())
	disk := filepath.Join(journal, "volume.img")
	writeGuestFile(t, disk, nil)
	must(os.Truncate(disk, size))
	must(state.WritePrivate(filepath.Join(journal, "verified.json"), receipt))
}

// guestPairOutput records every write. last decides the result of the last line.
type guestPairOutput struct {
	writes chan string
	last   func() error
}

func (o guestPairOutput) Write(data []byte) (int, error) {
	o.writes <- string(data)
	if string(data) == guestPairLine && o.last != nil {
		if err := o.last(); err != nil {
			return 0, err
		}
	}
	return len(data), nil
}

// The helper verified both values, but the CLI cannot finish. A verification must
// then look like any other failure, because its caller already lost one result. A
// reopen with the same fault keeps its own messages.
func TestGuestPairVerifyUnconfirmed(t *testing.T) {
	p := newGuestPairSample(t, guestPairReaderSource)
	p.finish(t)
	urls := ""
	for i, digit := range []string{"a", "b"} {
		urls += fmt.Sprintf("http://127.0.0.1:%d/%s\n", readGuestPort(t, p.roots[i], p.states[i]), strings.Repeat(digit, 32))
	}
	writeGuestFile(t, filepath.Join(p.inputs, "urls"), []byte(urls))
	tree := p.tree(t)
	seen := filepath.Join(p.inputs, "seen")

	const (
		unprinted = "stackfork: guest API pair reopened, but the result was not printed\n"
		uncleaned = "stackfork: guest API pair reopened, but the private helper copy was not removed\n"
	)
	leftover := strings.TrimSuffix(guestPairUnsure, "\n") + ". The private helper copy was not removed\n"

	// check looks at everything that one call of the CLI left behind.
	check := func(t *testing.T, kept bool) {
		t.Helper()
		data, err := os.ReadFile(seen)
		if err != nil {
			t.Fatal("the helper did not start", err)
		}
		if err := os.Remove(seen); err != nil {
			t.Fatal(err)
		}
		dir := string(data)
		if filepath.Dir(dir) != "/private/tmp" || !strings.HasPrefix(filepath.Base(dir), "sf-pair-") {
			t.Fatal("the helper ran in another directory", dir)
		}
		if _, err := os.Lstat(dir); kept && err != nil || !kept && !os.IsNotExist(err) {
			t.Error("unexpected private helper copy", kept, err)
		}
		if kept {
			if err := errors.Join(os.Chmod(dir, 0700), os.RemoveAll(dir)); err != nil {
				t.Error(err)
			}
		}
		if p.tree(t) != tree {
			t.Error("the call changed the saved pair")
		}
	}
	// call runs the CLI in this process, so that last can act during the write.
	call := func(t *testing.T, form, fault string, last func() error, code int, stderr string, writes ...string) {
		t.Helper()
		p.form = form
		writeGuestFile(t, filepath.Join(p.inputs, "fault"), []byte(fault))
		out := guestPairOutput{writes: make(chan string, 4), last: last}
		var diagnostics bytes.Buffer
		got := Run(p.command(t.Context(), p.bundle, p.pin).Args[1:], out, &diagnostics)
		if got != code || diagnostics.String() != stderr {
			t.Errorf("unexpected result of %s: %d %q", form, got, &diagnostics)
		}
		var published []string
		for len(out.writes) != 0 {
			published = append(published, <-out.writes)
		}
		if !slices.Equal(published, writes) {
			t.Errorf("unexpected output of %s in %d writes", form, len(published))
		}
		check(t, strings.Contains(fault, "kept"))
	}
	confirmed := func(t *testing.T) {
		t.Helper()
		call(t, "verify", "", nil, 0, "", guestPairLine)
	}
	confirmed(t)

	t.Run("closed_pipe", func(t *testing.T) {
		p.form = "verify"
		r, w := guestPipe(t)
		if err := r.Close(); err != nil {
			t.Fatal(err)
		}
		cmd := p.command(t.Context(), p.bundle, p.pin)
		var stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = w, &stderr
		err := cmd.Run()
		if cmd.ProcessState.ExitCode() != 1 || stderr.String() != guestPairUnsure {
			t.Errorf("unexpected result: %v %q", err, &stderr)
		}
		check(t, false)
	})
	t.Run("failed_write", func(t *testing.T) {
		closed := func() error { return errors.New("closed output") }
		call(t, "verify", "", closed, 1, guestPairUnsure, guestPairLine)
		call(t, "reopen", "", closed, 1, unprinted, urls, guestPairLine)
	})
	// The write has started when the signal comes, and it stays blocked until the
	// CLI has returned. Only the CLI catches the signal.
	t.Run("canceled_write", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		interrupt := func() error {
			err := syscall.Kill(os.Getpid(), syscall.SIGINT)
			<-release
			return err
		}
		call(t, "verify", "", interrupt, 1, guestPairUnsure, guestPairLine)
		call(t, "reopen", "", interrupt, 1, unprinted, urls, guestPairLine)
	})
	t.Run("kept_copy", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("root ignores directory permissions")
		}
		// The message must not tell a success of the helper from a failure.
		call(t, "verify", "kept", nil, 1, leftover)
		call(t, "verify", "kept failed", nil, 1, leftover)
		call(t, "reopen", "kept", nil, 1, uncleaned, urls)
	})

	// Repeating the verification is safe after each of these.
	confirmed(t)
}
