package lifecycle

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// CheckoutInstance is the environment of a checkout on a branch, prepared or not, and its
// state directory. One that was made before the project names changed keeps its name.
func CheckoutInstance(root, branch, newBase, legacyBase string) (project, instanceDir string, err error) {
	project, err = identity.ProjectName(root, branch)
	if err != nil {
		return "", "", err
	}
	old, err := identity.LegacyProjectName(root, branch)
	if err != nil {
		return "", "", err
	}
	m, err := state.ReadManifest(filepath.Join(legacyBase, old, "manifest.json"))
	if err != nil {
		return "", "", err
	}
	if m != nil {
		return old, filepath.Join(legacyBase, old), nil
	}
	return project, filepath.Join(newBase, project), nil
}

// Nameless marks a volume that belongs to a container and has no name of its own.
const Nameless = ", without a name"

var namelessID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ProjectVolumes lists the Docker volumes that `down --volumes` deletes: the ones with the
// label of the project, which is exact on the value and unique to the instance, and the
// ones without a name that its containers have ("db, without a name (93a8438dbc29)").
// An error never has the words of Docker, which can hold anything: a page shows it.
func ProjectVolumes(ctx context.Context, project string) ([]string, error) {
	label, what := "label=com.docker.compose.project="+project, "the Docker volumes of "+project
	named, err := listDocker(ctx, what, "volume", "ls", "--filter", label, "--format", "{{.Name}}")
	if err != nil {
		return nil, err
	}
	v := strings.Fields(named)
	slices.Sort(v)
	mounts, err := listDocker(ctx, what, "ps", "-a", "--no-trunc", "--filter", label, "--format", `{{.Label "com.docker.compose.service"}}{{"\t"}}{{.Mounts}}`)
	if err != nil {
		return nil, err
	}
	var nameless []Volume
	for _, line := range strings.Split(mounts, "\n") {
		service, list, _ := strings.Cut(line, "\t")
		nameless = append(nameless, namelessOf(service, list)...)
	}
	for _, one := range sorted(nameless) {
		v = append(v, one.String())
	}
	return v, nil
}

// Volume is one that `down --volumes` deletes. Service is the one that has it when only Docker
// gave it a name.
type Volume struct{ Name, Service string }

// String names it for a person: "db, without a name (93a8438dbc29)".
func (v Volume) String() string {
	if v.Service == "" {
		return v.Name
	}
	return fmt.Sprintf("%s%s (%s)", v.Service, Nameless, v.Name[:12])
}

// AllVolumes is ProjectVolumes of every project at once, with two questions to Docker.
func AllVolumes(ctx context.Context) (map[string][]Volume, error) {
	const label, what = "com.docker.compose.project", "the Docker volumes"
	named, err := listDocker(ctx, what, "volume", "ls", "--filter", "label="+label, "--format", `{{.Label "`+label+`"}}{{"\t"}}{{.Name}}`)
	if err != nil {
		return nil, err
	}
	mounts, err := listDocker(ctx, what, "ps", "-a", "--no-trunc", "--filter", "label="+label, "--format", `{{.Label "`+label+`"}}{{"\t"}}{{.Label "com.docker.compose.service"}}{{"\t"}}{{.Mounts}}`)
	if err != nil {
		return nil, err
	}
	all, nameless := map[string][]Volume{}, map[string][]Volume{}
	for _, line := range strings.Split(named, "\n") {
		if project, name, ok := strings.Cut(line, "\t"); ok {
			all[project] = append(all[project], Volume{Name: name})
		}
	}
	for _, line := range strings.Split(mounts, "\n") {
		if f := strings.Split(line, "\t"); len(f) == 3 {
			nameless[f[0]] = append(nameless[f[0]], namelessOf(f[1], f[2])...)
		}
	}
	for project, v := range all {
		all[project] = sorted(v)
	}
	for project, v := range nameless {
		all[project] = append(all[project], sorted(v)...)
	}
	return all, nil
}

// namelessOf are the volumes without a name in the mounts of a container of a service.
func namelessOf(service, mounts string) (out []Volume) {
	for _, m := range strings.Split(mounts, ",") {
		if namelessID.MatchString(m) {
			out = append(out, Volume{Name: m, Service: cmp.Or(service, "a container")})
		}
	}
	return out
}

// sorted has each volume one time: two containers can share one.
func sorted(v []Volume) []Volume {
	slices.SortFunc(v, func(a, b Volume) int { return strings.Compare(a.String(), b.String()) })
	return slices.Compact(v)
}

func listDocker(ctx context.Context, what string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.WaitDelay = time.Second // a child of it can keep the pipe open
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil || silentDocker(err) {
			err = errors.New("Docker does not answer")
		}
		return "", fmt.Errorf("could not list %s: %w", what, err)
	}
	return string(out), nil
}

// silentDocker says that the engine did not answer, from what the docker command wrote.
func silentDocker(err error) bool {
	exit := new(exec.ExitError)
	if !errors.As(err, &exit) {
		return false
	}
	said := strings.ToLower(string(exit.Stderr))
	return strings.Contains(said, "docker daemon") || strings.Contains(said, "connect to the docker api")
}

// NoMoreVolumes fails when a deletion would take a volume that the person did not agree
// to. Call it right before the deletion, with the locks held.
func NoMoreVolumes(ctx context.Context, project string, confirmed []string) error {
	now, err := ProjectVolumes(ctx, project)
	if err != nil {
		return err
	}
	if extra := slices.DeleteFunc(now, func(v string) bool { return slices.Contains(confirmed, v) }); len(extra) > 0 {
		return fmt.Errorf("more Docker volumes than you confirmed (%s)", strings.Join(extra, ", "))
	}
	return nil
}

// Runs says that a container or a local app of an instance runs now.
func Runs(ctx context.Context, project, instanceDir string) (bool, error) {
	out, err := listDocker(ctx, "the containers of "+project, "ps", "-q", "--filter", "label=com.docker.compose.project="+project, "--filter", "status=running")
	return err == nil && (out != "" || runningApp(instanceDir) != ""), err
}

// runningApp is the name of a local app of an instance that runs, "" when none does.
func runningApp(instanceDir string) string {
	if m, _ := state.ReadManifest(filepath.Join(instanceDir, "manifest.json")); m != nil {
		for name, app := range m.HostProcs {
			if state.HostIdentity(app) {
				return name
			}
		}
	}
	return ""
}

// cleanProjectVolumes removes the volumes of a project that Compose left: an older snapshot
// had them, and the newest one does not. A person agreed to lose them, because ProjectVolumes
// names every volume of the project.
func cleanProjectVolumes(stderr io.Writer, project string) error {
	out, err := docker("volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+project)
	if err != nil {
		return fmt.Errorf("could not list the Docker volumes of %s: %w", project, saidBy(err))
	}
	for _, name := range strings.Fields(out) {
		if _, err := docker("volume", "rm", name); err != nil {
			return fmt.Errorf("the volume %s stays: %w", name, saidBy(err))
		}
		fmt.Fprintf(stderr, "stackfork: removed the volume %s, which the snapshot does not have\n", name)
	}
	return nil
}

// saidBy is the error of a docker command in its own words.
func saidBy(err error) error {
	exit := new(exec.ExitError)
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		return errors.New(strings.TrimSpace(string(exit.Stderr)))
	}
	return err
}

// downByLabel is a `down --volumes` without a snapshot that Compose could read: what Docker
// has with the label of the project goes, as in `stackfork prune`.
func downByLabel(stderr io.Writer, project, instanceDir string) error {
	if err := LocalDocker(); err != nil {
		return err
	}
	if err := StopAllHosts(stderr, instanceDir, HostStopTimeout()); err != nil {
		fmt.Fprintln(stderr, "stackfork: some host processes could not be stopped; continuing with down")
	}
	out, err := docker("ps", "-a", "-q", "--filter", "label=com.docker.compose.project="+project)
	if err != nil {
		return fmt.Errorf("could not list the containers of %s: %w", project, saidBy(err))
	}
	if ids := strings.Fields(out); len(ids) > 0 {
		if _, err := docker(append([]string{"rm", "-f", "-v"}, ids...)...); err != nil {
			return fmt.Errorf("a container of %s stays: %w", project, saidBy(err))
		}
	}
	err = cleanProjectVolumes(stderr, project)
	CleanProjectNetworks(stderr, project)
	return err
}

// BuiltImages are the images that stackfork built for an instance: the ones of its snapshot
// that have the name of a service of it, `<project>-<service>:dev` (compose.Isolate).
func BuiltImages(instanceDir, project string) []string {
	data, err := os.ReadFile(filepath.Join(instanceDir, "compose.json"))
	if err != nil {
		return nil
	}
	var snap struct {
		Services map[string]struct {
			Image string `json:"image"`
		} `json:"services"`
	}
	if json.Unmarshal(data, &snap) != nil {
		return nil
	}
	var out []string
	for name, svc := range snap.Services {
		if want := project + "-" + name + ":dev"; svc.Image == want {
			out = append(out, want)
		}
	}
	slices.Sort(out)
	return out
}

// Remove is `down --volumes --forget`: the containers, the volumes, the images that stackfork
// built and the record of an instance go. No run of it can be in progress, and none can begin
// before the end. check is the last word before the deletion, nil when nobody was asked.
func Remove(stdout, stderr io.Writer, root, branch, project, instanceDir, newBase, legacyBase string, check func() error) (int, error) {
	run, err := runs.Hold(instanceDir) // before the instance lock, as in every run
	if err != nil {
		return 0, err
	}
	defer run.Release()
	lock, err := state.AcquireLock(filepath.Join(instanceDir, ".lock"))
	if err != nil {
		return 0, err
	}
	defer lock.Release()
	if check != nil {
		if err := check(); err != nil {
			return 0, err
		}
	}
	images, code := BuiltImages(instanceDir, project), 0
	_, bad := LoadAndValidateManifest(instanceDir, root, branch, project, "down")
	if m, _ := state.ReadManifest(filepath.Join(instanceDir, "manifest.json")); bad != nil && m != nil && m.Project == project && m.Root == root {
		// it is there, and nobody should have to prepare it again only to remove it
		fmt.Fprintf(stderr, "stackfork: the snapshot of %s is damaged, so what Docker has with its label goes\n", project)
		err = downByLabel(stderr, project, instanceDir)
	} else {
		code, err = Execute(stdout, stderr, "down", root, branch, project, instanceDir, newBase, legacyBase, Options{Volumes: true, Locked: true})
	}
	if err != nil || code != 0 {
		return code, err
	}
	if len(images) > 0 { // one that somebody uses stays, and one that was never built is no trouble
		cmd := exec.Command("docker", append([]string{"image", "rm"}, images...)...)
		cmd.Env = compose.DockerEnv(nil)
		cmd.Run() //nolint:errcheck // see above
	}
	if name := runningApp(instanceDir); name != "" { // without its record nobody finds the process again
		return 1, fmt.Errorf("the local app %s did not stop, so the environment stays in the list", name)
	}
	if err := ForgetInstance(stderr, instanceDir, newBase, legacyBase, lock, run); err != nil {
		return 1, err
	}
	fmt.Fprintf(stdout, "removed %s\n", project)
	return 0, nil
}

// ForgetInstance removes an instance's state directory (manifest, snapshot,
// runs, port records) and reloads the proxy so its route goes, the same
// removal `gc --apply` and `prune` do for each instance. Callers run it only
// after `down --volumes` succeeded. held are the locks of the instance that the caller has.
//
// The secret references the instance recorded stay behind in
// state.KeptSecrets while its checkout exists: they are where the person said
// a secret comes from, not data, and a later Start of the same checkout and
// branch records them again instead of starting without them.
func ForgetInstance(stderr io.Writer, instanceDir, newStateBase, legacyStateBase string, held ...*state.Lock) error {
	var keep map[string]string
	if m, _ := state.ReadManifest(filepath.Join(instanceDir, "manifest.json")); m != nil {
		if _, err := os.Stat(m.Root); err == nil { // ponytail: an orphan's refs go with it; nothing can prepare it again
			keep = m.ResolvedSecrets()
		}
	}
	entries, err := os.ReadDir(instanceDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("state removal failed: %w", err)
	}
	var locks []string
	for _, e := range entries {
		path := filepath.Join(instanceDir, e.Name())
		if e.Name() == ".lock" || e.Name() == ".run.lock" {
			locks = append(locks, path)
		} else if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("state removal failed: %w", err)
		}
	}
	if len(keep) > 0 {
		if err := state.WritePrivate(filepath.Join(instanceDir, state.KeptSecrets), keep); err != nil {
			return fmt.Errorf("keeping the secret references failed: %w", err)
		}
	}
	// The files of the locks go last: until then the caller keeps every other process out.
	// Whoever comes after that begins a new instance, and what it wrote stays.
	if runtime.GOOS == "windows" { // an open file cannot go there
		for _, l := range held {
			l.Release() //nolint:errcheck // it only closes
		}
	}
	for _, path := range locks {
		os.Remove(path) //nolint:errcheck // a file without a use
	}
	os.Remove(instanceDir) //nolint:errcheck // not empty: the kept references, or a new instance
	ReloadProxyIfRunning(stderr, newStateBase, legacyStateBase)
	return nil
}
