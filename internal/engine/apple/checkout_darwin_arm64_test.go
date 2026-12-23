//go:build enginevm && enginecli

package apple

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/engine/apple/testdata/probe"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// Pin the source before passing it to Compose, which can read other files.
const checkoutPin = "770e4d55c7685105236f61e7ea5f81bd8bfe323ee1db0a52b17c50e0a9f030e6"

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

// Accept only prepare's own private output for the fixed test source.
// Check the original file too. Isolation can remove unsupported options.
func checkoutIdentity(root, branch, host string, source, snapshot []byte, m *state.Manifest) error {
	project, err := identity.ProjectName(root, branch)
	path := filepath.Join(root, "compose.yaml")
	if err != nil || m == nil || m.Root != root || m.Branch != branch || m.Project != project || m.Hostname != host ||
		len(m.Files) != 1 || m.Files[0] != path || len(m.Inputs) != 1 || m.Inputs[path] != checkoutPin || digest(source) != checkoutPin || m.ConfigSHA256 != digest(snapshot) ||
		m.EnvFile != nil || len(m.ResolvedSecrets()) != 0 {
		return composeplan.ErrIdentity
	}
	return nil
}

func checkoutPlan(root, branch, host string, source, snapshot []byte, m *state.Manifest) (composeplan.Plan, error) {
	if checkoutIdentity(root, branch, host, source, snapshot, m) != nil || len(m.Ports) != 0 {
		return composeplan.Plan{}, composeplan.ErrIdentity
	}
	plan, err := composeplan.FromSnapshot(snapshot, root, branch, fixtureBudget())
	if err != nil {
		return composeplan.Plan{}, err
	}
	if _, err = selectAPI(plan); err != nil {
		return composeplan.Plan{}, err
	}
	return plan, nil
}

type checkoutFixture struct {
	dir, root, cli string
	command        checkoutCommand
	runIn          func(*testing.T, string, string, ...string)
}

func (f checkoutFixture) stableCommand(ctx context.Context, args ...string) *exec.Cmd {
	args = append([]string{"--state-dir", filepath.Join(f.dir, "stable"), "--legacy-state-dir", filepath.Join(f.dir, "stable-legacy")}, args...)
	cmd := f.command(ctx, f.root, filepath.Dir(f.cli), f.cli, args...)
	cmd.Env = append(cmd.Env, "STACKFORK_PORT_RANGE_END="+strconv.Itoa(stablePortEnd))
	return cmd
}

func newCheckout(t *testing.T) checkoutFixture {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "repo")
	home := filepath.Join(dir, "home")
	bin := filepath.Join(dir, "bin")
	base := filepath.Join(dir, "state")
	for _, path := range []string{root, home, bin, filepath.Join(home, ".docker", "cli-plugins")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"docker", "docker-compose"} {
		p, err := exec.LookPath(tool)
		if err != nil || !filepath.IsAbs(p) {
			t.Fatal("missing absolute client executable", tool)
		}
		dst := filepath.Join(bin, tool)
		if tool == "docker-compose" {
			dst = filepath.Join(home, ".docker", "cli-plugins", tool)
		}
		if err := os.Symlink(p, dst); err != nil {
			t.Fatal(err)
		}
	}
	cli := filepath.Join(bin, "stackfork")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	build := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", cli, "../../../cmd/stackfork")
	build.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOENV=off", "GOWORK=off", "GOFLAGS=", "GOPROXY=off", "CGO_ENABLED=0")
	build.WaitDelay = 2 * time.Second
	if err := build.Run(); err != nil {
		t.Fatal("build Stackfork", err)
	}
	command := func(ctx context.Context, cwd, path, name string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = cwd
		cmd.WaitDelay = time.Second
		cmd.Env = []string{"PATH=" + path + ":/usr/bin:/bin", "HOME=" + home, "TMPDIR=" + dir,
			"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
			"DOCKER_CONFIG=" + filepath.Join(home, ".docker"), "DOCKER_HOST=unix://" + filepath.Join(dir, "absent.sock")}
		return cmd
	}
	runIn := func(t *testing.T, cwd, name string, args ...string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		if err := command(ctx, cwd, bin, name, args...).Run(); err != nil {
			t.Fatal(filepath.Base(name), "in temporary checkout", err)
		}
	}
	run := func(name string, args ...string) { t.Helper(); runIn(t, root, name, args...) }
	source, err := os.ReadFile("../composeplan/testdata/compose.yaml")
	if err != nil || digest(source) != checkoutPin {
		t.Fatal("unexpected sample source")
	}
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), source, 0600); err != nil {
		t.Fatal(err)
	}
	run("/usr/bin/git", "init", "-q", "--template=", "-b", "main")
	run("/usr/bin/git", "add", "compose.yaml")
	run("/usr/bin/git", "-c", "user.name=Fixture", "-c", "user.email=test@example.invalid", "commit", "-qm", "Add API fixture")
	run("/usr/bin/git", "branch", "topic")
	run(cli, "--state-dir", base, "--legacy-state-dir", filepath.Join(dir, "legacy"), "learn")
	return checkoutFixture{dir, root, cli, command, runIn}
}

func TestPreparedCheckouts(t *testing.T) {
	f := newCheckout(t)
	dir, root, cli, command, runIn := f.dir, f.root, f.cli, f.command, f.runIn
	bin, base := filepath.Dir(cli), filepath.Join(dir, "state")
	run := func(name string, args ...string) { t.Helper(); runIn(t, root, name, args...) }
	branches := []string{"main", "topic"}
	t.Run("paired", func(t *testing.T) {
		checkPair(t, dir, root, cli, runIn, command, false)
	})
	t.Run("paired-volumes", func(t *testing.T) {
		checkPair(t, dir, root, cli, runIn, command, true)
	})
	t.Run("stable", func(t *testing.T) {
		stable := filepath.Join(dir, "stable")
		if err := checkStable(t, root, stable, f.stableCommand, nil); err != nil {
			t.Fatal(err)
		}
	})
	var previous []byte
	for i, branch := range branches {
		run("/usr/bin/git", "switch", "-q", branch)
		host := branch + ".localhost"
		run(cli, "--state-dir", base, "--legacy-state-dir", filepath.Join(dir, "legacy"), "prepare", "--random-ports", "--hostname", host, "-f", "compose.yaml")
		project, err := identity.ProjectName(root, branch)
		if err != nil {
			t.Fatal(err)
		}
		instance := filepath.Join(base, project)
		m, err := state.ReadManifest(filepath.Join(instance, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := os.ReadFile(filepath.Join(instance, "compose.json"))
		if err != nil {
			t.Fatal(err)
		}
		current, err := os.ReadFile(filepath.Join(root, "compose.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		plan, err := checkoutPlan(root, branch, host, current, snapshot, m)
		if err != nil {
			t.Fatal("prepared branch rejected", err)
		}
		if _, err := checkoutPlan(root, branch, host, []byte("changed"), snapshot, m); !errors.Is(err, composeplan.ErrIdentity) {
			t.Fatal("accepted changed source")
		}
		if _, err := checkoutPlan(root, branch, host, current, append(bytes.Clone(snapshot), ' '), m); !errors.Is(err, composeplan.ErrIdentity) {
			t.Fatal("accepted stale snapshot")
		}
		if previous != nil {
			swapped := *m
			swapped.ConfigSHA256 = digest(previous)
			if _, err := checkoutPlan(root, branch, host, current, previous, &swapped); !errors.Is(err, composeplan.ErrIdentity) {
				t.Fatal("accepted the other branch's snapshot")
			}
		}
		previous = snapshot
		run := func(name string, partial bool) {
			t.Run(name, func(t *testing.T) {
				profile := coldProfile{
					plan: plan, hostname: m.Hostname, other: branches[1-i] + ".localhost",
					disk: newDisk(t), partialWrite: partial,
				}
				if name == "topic" {
					profile.loss = &launcherLoss{}
				}
				if name == "main" {
					profile.publish = checkoutProxy(plan, base, func(ctx context.Context, args ...string) *exec.Cmd {
						return command(ctx, root, bin, cli, append([]string{"--state-dir", base, "--legacy-state-dir", filepath.Join(dir, "legacy")}, args...)...)
					})
				}
				runProfile(t, probe.Normal, noFault, profile)
				if name == "topic" && (profile.loss == nil || !profile.loss.replaced) {
					t.Fatal("missing supervised replacement")
				}
			})
		}
		run(branch, false)
		if i == 0 {
			run("interrupted-write", true)
			shared := func(name string, fault firstBootFault) {
				t.Run(name, func(t *testing.T) {
					runProfile(t, probe.SharedWake, fault, coldProfile{
						plan: plan, hostname: m.Hostname, other: branches[1-i] + ".localhost", disk: newDisk(t),
					})
				})
			}
			shared("shared-wake", noFault)
			shared("interrupted-wake", interruptWake)
			shared("stopped-retry", stopBeforeRetry)
			shared("in-place-retry", retryInPlace)
		}
	}
}
