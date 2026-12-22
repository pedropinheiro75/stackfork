//go:build enginevm && enginecli

package apple

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/control"
	"github.com/pedropinheiro75/stackfork/internal/engine/forward"
	"github.com/pedropinheiro75/stackfork/internal/engine/recovery"
	"github.com/pedropinheiro75/stackfork/internal/engine/relay"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

type preparedInput struct {
	manifest         *state.Manifest
	source, snapshot []byte
	launch           recovery.Record
}

// The two slots belong to fixed local copies. The manifest must match
// this identity before its hostname can be used by the proxy.
func pairIdentity(dir string, i int) (root, branch, host string) {
	branch = [2]string{"main", "topic"}[i]
	return filepath.Join(dir, "copy-"+branch), branch, branch + ".localhost"
}

// The test owns the journal and performs no concurrent state changes.
// Validate both plans and both reservations before the first bind.
func reservePair(ctx context.Context, dir string, s *recovery.Store, pair [2]preparedInput, reserve func(forward.Service, int) (*forward.Port, error)) ([2]*forward.Port, error) {
	var none [2]*forward.Port
	var services [2]forward.Service
	for i, item := range pair {
		root, branch, host := pairIdentity(dir, i)
		plan, err := checkoutPlan(root, branch, host, item.source, item.snapshot, item.manifest)
		if err != nil {
			return none, err
		}
		owner := sha256.Sum256([]byte(plan.Project))
		key := recovery.Key{Project: owner, Volume: uint32(i + 1)}
		if item.launch.Key != key || item.launch.Phase != recovery.Starting || (i == 1 && owner == services[0].Project) {
			return none, composeplan.ErrIdentity
		}
		current, err := s.Load(key)
		if err != nil {
			return none, err
		}
		if current != item.launch {
			return none, recovery.ErrStale
		}
		services[i] = forward.Service{Project: owner, Slot: 1}
	}
	a, err := reserve(services[0], 0)
	if err != nil {
		return none, err
	}
	b, err := reserve(services[1], 0)
	if err != nil {
		if closeErr := a.Close(ctx); closeErr != nil {
			return none, errors.Join(err, closeErr)
		}
		return none, err
	}
	return [2]*forward.Port{a, b}, nil
}

// Each prepare holds its instance lock when it asks Docker to render
// the model. Neither command can finish until both reach that point.
const pairDocker = `#!/bin/sh
set -eu
bin=${0%/*}
[ "$1" = compose ] && [ "$4" = --project-directory ] || exit 1
case "$5" in
    */copy-main) self=main peer=topic ;;
    */copy-topic) self=topic peer=main ;;
    *) exit 1 ;;
esac
: > "$bin/$self"
i=0
while [ ! -f "$bin/$peer" ]; do
    i=$((i+1))
    [ "$i" -lt 300 ] || exit 1
    /bin/sleep 0.01
done
exec "$bin/real/docker" "$@"
`

type checkoutCommand func(context.Context, string, string, string, ...string) *exec.Cmd

func preparePair(t *testing.T, dir, cli string, args []string, command checkoutCommand) {
	t.Helper()
	bin := filepath.Join(dir, "paired-bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(cli), filepath.Join(bin, "real")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(pairDocker), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	var results [2]error
	for i := range results {
		root, _, host := pairIdentity(dir, i)
		cmd := command(ctx, root, bin, cli, append(args, "prepare", "--random-ports", "--hostname", host, "-f", "compose.yaml")...)
		wg.Go(func() { results[i] = cmd.Run() })
	}
	wg.Wait()
	for i, err := range results {
		_, branch, _ := pairIdentity(dir, i)
		if err != nil {
			t.Fatal("paired prepare", branch, err)
		}
		if _, err := os.Stat(filepath.Join(bin, branch)); err != nil {
			t.Fatal("missing Compose rendezvous", branch, err)
		}
	}
}

func checkPair(t *testing.T, dir, repo, cli string, run func(*testing.T, string, string, ...string), command checkoutCommand, volumes bool) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	if volumes {
		dir = filepath.Join(dir, "volumes")
		must(os.Mkdir(dir, 0700))
	}
	base := filepath.Join(dir, "paired-state")
	args := []string{"--state-dir", base, "--legacy-state-dir", filepath.Join(dir, "paired-legacy")}
	for i := range 2 {
		root, branch, _ := pairIdentity(dir, i)
		run(t, dir, "/usr/bin/git", "clone", "--quiet", "--local", "--no-hardlinks", "--template=", "--branch", branch, repo, root)
		source, err := os.ReadFile(filepath.Join(root, "compose.yaml"))
		must(err)
		if digest(source) != checkoutPin {
			t.Fatal("unexpected copied source")
		}
		run(t, root, cli, append(args, "learn")...)
	}
	preparePair(t, dir, cli, args, command)
	journal := t.TempDir()
	must(os.Chmod(journal, 0700))
	store, err := recovery.Open(journal)
	must(err)
	defer func() { must(store.Close()) }()
	var pair [2]preparedInput
	for i := range pair {
		root, branch, _ := pairIdentity(dir, i)
		project, err := identity.ProjectName(root, branch)
		must(err)
		instance := filepath.Join(base, project)
		m, err := state.ReadManifest(filepath.Join(instance, "manifest.json"))
		must(err)
		source, err := os.ReadFile(filepath.Join(root, "compose.yaml"))
		must(err)
		snapshot, err := os.ReadFile(filepath.Join(instance, "compose.json"))
		must(err)
		r, err := store.Create(recovery.Key{Project: sha256.Sum256([]byte(project)), Volume: uint32(i + 1)})
		must(err)
		r, err = store.Update(r, recovery.Starting)
		must(err)
		pair[i] = preparedInput{m, source, snapshot, r}
	}
	if volumes {
		checkPairDisks(t, dir, store, pair)
		return
	}
	refuse := func(bad [2]preparedInput, want error) {
		t.Helper()
		ports, err := reservePair(t.Context(), dir, store, bad, func(forward.Service, int) (*forward.Port, error) {
			t.Fatal("bound before checking the pair")
			return nil, forward.ErrRoute
		})
		if !errors.Is(err, want) || ports != [2]*forward.Port{} {
			t.Fatal("unexpected admission", err)
		}
	}
	refuse([2]preparedInput{pair[0], pair[0]}, composeplan.ErrIdentity)
	bad := pair
	changed := *bad[1].manifest
	changed.Hostname = pair[0].manifest.Hostname
	bad[1].manifest = &changed
	refuse(bad, composeplan.ErrIdentity)
	bad = pair
	swapped := *pair[1].manifest
	bad[1].snapshot = pair[0].snapshot
	swapped.ConfigSHA256 = digest(bad[1].snapshot)
	bad[1].manifest = &swapped
	refuse(bad, composeplan.ErrIdentity)
	bad = pair
	bad[1].launch.Volume = pair[0].launch.Volume
	refuse(bad, composeplan.ErrIdentity)
	bad = pair
	bad[1].launch.Project = pair[0].launch.Project
	refuse(bad, composeplan.ErrIdentity)
	bad = pair
	bad[1].launch.Generation++
	refuse(bad, recovery.ErrStale)
	checkPairPorts(t, dir, store, pair)
	stopped, err := store.Update(pair[1].launch, recovery.Stopped)
	must(err)
	refuse(pair, recovery.ErrStale)
	pair[1].launch = stopped
	refuse(pair, composeplan.ErrIdentity)
}

func checkPairPorts(t *testing.T, dir string, s *recovery.Store, pair [2]preparedInput) {
	t.Helper()
	ctx := t.Context()
	var first *forward.Port
	ports, err := reservePair(ctx, dir, s, pair, func(service forward.Service, port int) (*forward.Port, error) {
		if first != nil {
			return nil, forward.ErrBusy
		}
		var err error
		first, err = forward.Reserve(service, port)
		return first, err
	})
	if err != forward.ErrBusy || first == nil || ports != [2]*forward.Port{} {
		t.Fatal("partial allocation", err)
	}
	noop := func(context.Context, forward.Route, net.Conn) {}
	route := func(i int) forward.Route {
		r := pair[i].launch
		return forward.Route{Service: forward.Service{Project: r.Project, Slot: 1}, Generation: r.Generation}
	}
	if err := first.Activate(route(0), noop); err != net.ErrClosed {
		t.Fatal("first port still open", err)
	}
	// A closed flag alone does not prove that the listener was released.
	rebound, err := net.Listen("tcp4", first.Address())
	if err != nil {
		t.Fatal("first port still reserved", err)
	}
	if err := rebound.Close(); err != nil {
		t.Fatal(err)
	}
	var owners []forward.Service
	ports, err = reservePair(ctx, dir, s, pair, func(service forward.Service, port int) (*forward.Port, error) {
		owners = append(owners, service)
		return forward.Reserve(service, port)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, port := range ports {
		defer func() {
			if err := port.Close(ctx); err != nil {
				t.Error(err)
			}
		}()
	}
	if len(owners) != 2 || owners[0] != route(0).Service || owners[1] != route(1).Service {
		t.Fatal("wrong port owners")
	}
	if ports[0].Address() == ports[1].Address() {
		t.Fatal("shared port")
	}
	for i, p := range ports {
		host, _, err := net.SplitHostPort(p.Address())
		if err != nil || host != "127.0.0.1" {
			t.Fatal("unexpected bind", err)
		}
		if err := p.Activate(route(1-i), noop); err != forward.ErrRoute {
			t.Fatal("crossed route", err)
		}
		if got, err := s.Load(pair[i].launch.Key); err != nil || got != pair[i].launch {
			t.Fatal("reservation changed", err)
		}
	}
}

func checkPairDisks(t *testing.T, dir string, store *recovery.Store, pair [2]preparedInput) {
	t.Helper()
	disk := newDisk(t)
	var owners probe.PairDisk
	for _, phase := range []string{probe.PairCreate, probe.PairResume, probe.PairHTTP,
		probe.PairConcurrent, probe.PairStopMain, probe.PairStopTopic,
		probe.PairWakeMain, probe.PairWakeTopic, probe.PairVerify} {
		for i, item := range pair {
			if phase != probe.PairCreate {
				r, err := store.Update(item.launch, recovery.Starting)
				if err != nil {
					t.Fatal(err)
				}
				pair[i].launch = r
				if phase == probe.PairResume {
					owners[i].Proof = sha256.Sum256(owners[i].Proof[:])
				}
			} else {
				var token [16]byte
				rand.Read(token[:])
				hex.Encode(owners[i].Proof[:], token[:])
			}
			r := pair[i].launch
			owners[i].Project, owners[i].Volume, owners[i].Generation = r.Project, r.Volume, r.Generation
		}
		// Reserve only after comparing both pinned snapshots and records.
		// The first two boots leave the ports inactive.
		ports, err := reservePair(t.Context(), dir, store, pair, forward.Reserve)
		if err != nil {
			t.Fatal(err)
		}
		func() {
			for _, port := range ports {
				defer func() {
					if err := port.Close(t.Context()); err != nil {
						t.Error(err)
					}
				}()
			}
			t.Log(phase)
			stop := func() {
				for i, item := range pair {
					r, err := store.Update(item.launch, recovery.Stopped)
					if err != nil {
						t.Fatal(err)
					}
					pair[i].launch = r
				}
			}
			boot := &pairBoot{owners: owners, stop: stop}
			if probe.PairRoutes(phase) {
				boot.serve = func(ctx context.Context, link *relay.Projects, client *control.Client) {
					checkPairHTTP(t, ctx, phase, link, client, owners, store, &pair, ports)
				}
				boot.stop = func() {
					for _, item := range pair {
						if got, err := store.Load(item.launch.Key); err != nil || got != item.launch || got.Phase != recovery.Stopped {
							t.Fatal("missing saved stop", err)
						}
					}
				}
			}
			runGuestDisk(t, false, disk, phase, nil, boot)
		}()
	}
	for _, item := range pair {
		if r, err := store.Recover(item.launch.Key); err != nil || r != item.launch || r.Phase != recovery.Stopped {
			t.Fatal("unexpected paired recovery", r, err)
		}
	}
}

func TestPairDiskAdmission(t *testing.T) {
	t.Run("HTTP", checkPairedRead)
	var pair probe.PairDisk
	for i := range pair {
		pair[i].Project[0] = byte(i + 1)
		pair[i].Volume = uint32(i + 1)
		pair[i].Generation = 2
		for j := range pair[i].Proof {
			pair[i].Proof[j] = 'a' + byte(i)
		}
	}
	raw := func(p probe.PairDisk) []byte {
		data, err := binary.Append(nil, binary.BigEndian, p)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	data := raw(pair)
	if got, err := probe.DecodePair(probe.PairCreate, data); err != nil || got != pair {
		t.Fatal(err)
	}
	reject := func(data []byte) {
		if got, err := probe.DecodePair(probe.PairCreate, data); err == nil || got != (probe.PairDisk{}) {
			t.Fatal("accepted invalid disk pair")
		}
	}
	for i := range data {
		reject(data[:i])
	}
	reject(append(data, 0))
	if _, err := probe.DecodePair(probe.PairResume, data); err == nil {
		t.Fatal("stale generation")
	}
	if _, err := probe.DecodePair("unknown", data); err == nil {
		t.Fatal("accepted unknown phase")
	}
	resumed := pair
	for i := range resumed {
		resumed[i].Generation++
		resumed[i].Proof = sha256.Sum256(resumed[i].Proof[:])
	}
	if got, err := probe.DecodePair(probe.PairResume, raw(resumed)); err != nil || got != resumed {
		t.Fatal("valid resume refused", err)
	}
	third := resumed
	for i := range third {
		third[i].Generation++
	}
	if got, err := probe.DecodePair(probe.PairHTTP, raw(third)); err != nil || got != third {
		t.Fatal("HTTP boot refused", err)
	}
	if _, err := probe.DecodePair(probe.PairHTTP, raw(resumed)); err == nil {
		t.Fatal("stale HTTP boot")
	}
	for i, phase := range []string{probe.PairConcurrent, probe.PairStopMain, probe.PairStopTopic} {
		if !probe.PairRoutes(phase) || probe.Withdrawn(phase) != i-1 {
			t.Fatal("wrong withdrawal target", phase)
		}
		if _, err := probe.DecodePair(phase, raw(third)); err == nil {
			t.Fatal("previous generation accepted", phase)
		}
		for i := range third {
			third[i].Generation++
		}
		if got, err := probe.DecodePair(phase, raw(third)); err != nil || got != third {
			t.Fatal("valid paired boot refused", phase, err)
		}
	}
	for _, tc := range []struct {
		phase      string
		generation [2]uint64
		target     int
	}{
		{probe.PairWakeMain, [2]uint64{8, 8}, 0},
		{probe.PairWakeTopic, [2]uint64{10, 9}, 1},
		{probe.PairVerify, [2]uint64{11, 11}, -1},
	} {
		if probe.WakeTarget(tc.phase) != tc.target || !probe.PairRoutes(tc.phase) {
			t.Fatal("wrong wake target", tc.phase)
		}
		for i := range third {
			third[i].Generation = tc.generation[i]
		}
		if got, err := probe.DecodePair(tc.phase, raw(third)); err != nil || got != third {
			t.Fatal("valid wake boot refused", tc.phase, err)
		}
		for i := range third {
			stale := third
			stale[i].Generation--
			if _, err := probe.DecodePair(tc.phase, raw(stale)); err == nil {
				t.Fatal("accepted stale owner", tc.phase, i)
			}
		}
	}
	resumed[1].Proof = [32]byte{}
	if _, err := probe.DecodePair(probe.PairResume, raw(resumed)); err == nil {
		t.Fatal("missing digest")
	}
	for _, change := range []func(*probe.PairDisk){
		func(p *probe.PairDisk) { p[1].Project = p[0].Project },
		func(p *probe.PairDisk) { p[1].Project = [32]byte{} },
		func(p *probe.PairDisk) { p[0], p[1] = p[1], p[0] },
		func(p *probe.PairDisk) { p[1].Volume = 1 },
		func(p *probe.PairDisk) { p[1].Generation++ },
		func(p *probe.PairDisk) { p[0].Proof = p[1].Proof },
		func(p *probe.PairDisk) { p[0].Proof[0] = 'G' },
	} {
		bad := pair
		change(&bad)
		reject(raw(bad))
	}
}
