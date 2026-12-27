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
func ProjectVolumes(ctx context.Context, project, instanceDir string) ([]string, error) {
	v, err := namedVolumes(ctx, project, instanceDir)
	if err != nil {
		return nil, err
	}
	mounts, err := listDocker(ctx, "the Docker volumes of "+project, "ps", "-a", "--no-trunc", "--filter", "label=com.docker.compose.project="+project, "--format", `{{.Label "com.docker.compose.service"}}{{"\t"}}{{.Mounts}}`)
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

// namedVolumes are the ones of an instance that have a name: with the label of the project,
// also when only an older snapshot had them, or declared in the snapshot.
func namedVolumes(ctx context.Context, project, instanceDir string) ([]string, error) {
	list := func(filter string) ([]string, error) {
		out, err := listDocker(ctx, "the Docker volumes of "+project, "volume", "ls", "--filter", filter, "--format", "{{.Name}}")
		return strings.Fields(out), err
	}
	v, err := list("label=com.docker.compose.project=" + project)
	if declared := DeclaredVolumes(instanceDir, project); err == nil && len(declared) > 0 {
		var there []string
		there, err = list("name=" + project + "_")
		v = append(v, slices.DeleteFunc(there, func(name string) bool { return !slices.Contains(declared, name) })...)
	}
	if err != nil {
		return nil, err
	}
	slices.Sort(v)
	return slices.Compact(v), nil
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

// AllVolumes is ProjectVolumes of many projects at once, with two questions to Docker. dirs has
// the instance directory of each.
func AllVolumes(ctx context.Context, dirs map[string]string) (map[string][]Volume, error) {
	const label, what = "com.docker.compose.project", "the Docker volumes"
	named, err := listDocker(ctx, what, "volume", "ls", "--format", `{{.Label "`+label+`"}}{{"\t"}}{{.Name}}`)
	if err != nil {
		return nil, err
	}
	mounts, err := listDocker(ctx, what, "ps", "-a", "--no-trunc", "--filter", "label="+label, "--format", `{{.Label "`+label+`"}}{{"\t"}}{{.Label "com.docker.compose.service"}}{{"\t"}}{{.Mounts}}`)
	if err != nil {
		return nil, err
	}
	all := map[string][]Volume{}
	for project, dir := range dirs {
		var its, nameless []Volume
		declared := DeclaredVolumes(dir, project)
		for _, line := range strings.Split(named, "\n") {
			if of, name, _ := strings.Cut(line, "\t"); of == project || slices.Contains(declared, name) {
				its = append(its, Volume{Name: name})
			}
		}
		for _, line := range strings.Split(mounts, "\n") {
			if f := strings.Split(line, "\t"); len(f) == 3 && f[0] == project {
				nameless = append(nameless, namelessOf(f[1], f[2])...)
			}
		}
		all[project] = append(sorted(its), sorted(nameless)...)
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
func NoMoreVolumes(ctx context.Context, project, instanceDir string, confirmed []string) error {
	now, err := ProjectVolumes(ctx, project, instanceDir)
	if err != nil {
		return err
	}
	if extra := slices.DeleteFunc(now, func(v string) bool { return slices.Contains(confirmed, v) }); len(extra) > 0 {
		return fmt.Errorf("more Docker volumes than you confirmed (%s)", strings.Join(extra, ", "))
	}
	return nil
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

// agreedVolumes are the ones that a removal can take: what a person agreed to, or, when
// nobody was asked, the ones of this moment.
func agreedVolumes(project, instanceDir string, agreed *[]string) ([]string, error) {
	if agreed != nil {
		return *agreed, nil
	}
	return namedVolumes(context.Background(), project, instanceDir)
}

// cleanProjectVolumes removes the volumes of a project that Compose left: an older snapshot
// had them, and the newest one does not. One that is not in agreed came after the question,
// or after the command began, and stays.
func cleanProjectVolumes(stderr io.Writer, project, instanceDir string, agreed []string) error {
	left, err := namedVolumes(context.Background(), project, instanceDir)
	if err != nil {
		return err
	}
	for _, name := range left {
		if !slices.Contains(agreed, name) {
			return fmt.Errorf("the volume %s came in the meantime, so it stays", name)
		}
	}
	for _, name := range left {
		if _, err := docker("volume", "rm", name); err != nil {
			return fmt.Errorf("the volume %s stays: %w", name, saidBy(err))
		}
		fmt.Fprintf(stderr, "stackfork: removed the volume %s, which the snapshot does not have\n", name)
	}
	return nil
}

// cleanProjectImages removes the images that stackfork built for a project, also the ones that
// only an older snapshot had. One that a container of somebody else uses stays, and that is no
// trouble. Any other one that stays is, because without the record nobody removes it any more.
func cleanProjectImages(project string) error {
	list := func() ([]string, error) {
		out, err := docker("image", "ls", "--filter", "label=com.docker.compose.project="+project, "--filter", "reference="+project+"-*:dev", "--format", "{{.Repository}}:{{.Tag}}")
		if err != nil {
			err = fmt.Errorf("could not list the images of %s: %w", project, saidBy(err))
		}
		return strings.Fields(out), err
	}
	images, err := list()
	if err != nil || len(images) == 0 {
		return err
	}
	if _, err := docker(append([]string{"image", "rm"}, images...)...); err != nil {
		left, again := list()
		if again != nil {
			return again
		}
		for _, image := range left {
			if users, _ := docker("ps", "-a", "-q", "--filter", "ancestor="+image); users == "" {
				return fmt.Errorf("the image %s stays: %w", image, saidBy(err))
			}
		}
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

// ownManifest says that the manifest of an instance is really its own: it has the project, the
// checkout, and a branch that together give the project its name.
func ownManifest(instanceDir, root, project string) bool {
	m, _ := state.ReadManifest(filepath.Join(instanceDir, "manifest.json"))
	if m == nil || m.Project != project || m.Root != root {
		return false
	}
	name, err := ProjectNameForInstance(root, m.Branch, m.Project)
	return err == nil && name == project
}

// downByLabel is a `down --volumes` without a snapshot that Compose could read: what Docker
// has with the label of the project goes, as in `stackfork prune`. A container that stackfork
// did not make stays, and so does its volume.
func downByLabel(stderr io.Writer, project, instanceDir string, agreed []string) error {
	if err := LocalDocker(); err != nil {
		return err
	}
	if err := StopAllHosts(stderr, instanceDir, HostStopTimeout()); err != nil {
		fmt.Fprintln(stderr, "stackfork: some host processes could not be stopped; continuing with down")
	}
	out, err := docker("ps", "-a", "--filter", "label=com.docker.compose.project="+project,
		"--format", `{{.ID}}{{"\t"}}{{.Label "`+identity.LabelRoot+`"}}{{.Label "`+identity.LegacyLabelRoot+`"}}`)
	if err != nil {
		return fmt.Errorf("could not list the containers of %s: %w", project, saidBy(err))
	}
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		if id, root, _ := strings.Cut(line, "\t"); root != "" {
			ids = append(ids, id)
		}
	}
	if len(ids) > 0 {
		if _, err := docker(append([]string{"rm", "-f", "-v"}, ids...)...); err != nil {
			return fmt.Errorf("a container of %s stays: %w", project, saidBy(err))
		}
	}
	err = cleanProjectVolumes(stderr, project, instanceDir, agreed)
	CleanProjectNetworks(stderr, project)
	return err
}

// snapshot is what a removal needs of the compose.json of an instance.
type snapshot struct {
	Services map[string]struct{ Image string }
	Volumes  map[string]struct{ Name string }
}

func readSnapshot(instanceDir string) (s snapshot) {
	data, _ := os.ReadFile(filepath.Join(instanceDir, "compose.json"))
	json.Unmarshal(data, &s) //nolint:errcheck // a removal takes what a damaged one still says
	return s
}

// BuiltImages are the images that stackfork built for an instance: the ones of its snapshot
// that have the name of a service of it, `<project>-<service>:dev` (compose.Isolate).
func BuiltImages(instanceDir, project string) (out []string) {
	for name, svc := range readSnapshot(instanceDir).Services {
		if want := project + "-" + name + ":dev"; svc.Image == want {
			out = append(out, want)
		}
	}
	slices.Sort(out)
	return out
}

// DeclaredVolumes are the names that the snapshot of an instance has for its volumes,
// `<project>_<volume>` (compose.Isolate). Compose deletes by them, also one that has no label
// of Compose: `clone-db` makes such a one before the first start.
func DeclaredVolumes(instanceDir, project string) (out []string) {
	for _, v := range readSnapshot(instanceDir).Volumes {
		if strings.HasPrefix(v.Name, project+"_") {
			out = append(out, v.Name)
		}
	}
	return out
}

// lockPatience is how long a removal waits for the lock of an instance. Most who take it
// need a moment, and a copy of a database needs minutes.
var lockPatience = 2 * time.Second

// lockSoon takes a lock, and gives up when somebody works with it: what a command writes now
// must not go right after its end.
func lockSoon(path string) (*state.Lock, error) {
	for end := time.Now().Add(lockPatience); ; time.Sleep(50 * time.Millisecond) {
		lock, err := state.TryLock(path)
		if !errors.Is(err, state.ErrLocked) {
			return lock, err
		}
		if time.Now().After(end) {
			return nil, errors.New("another command uses this environment. Wait for its end, then try again")
		}
	}
}

// Remove is `down --volumes --forget`: the containers, the volumes, the images that stackfork
// built and the record of an instance go. No run of it can be in progress, and none can begin
// before the end. agreed are the volumes that a person agreed to, and check is the last word
// before the deletion. Both are nil when nobody was asked.
func Remove(stdout, stderr io.Writer, root, branch, project, instanceDir, newBase, legacyBase string, agreed *[]string, check func() error) (int, error) {
	run, err := runs.Hold(instanceDir) // before the instance lock, as in every run
	if err != nil {
		return 0, err
	}
	defer run.Release()
	lock, err := lockSoon(filepath.Join(instanceDir, ".lock"))
	if err != nil {
		return 0, err
	}
	defer lock.Release()
	if check != nil {
		if err := check(); err != nil {
			return 0, err
		}
	}
	code := 0
	if _, bad := LoadAndValidateManifest(instanceDir, root, branch, project, "down"); bad != nil && ownManifest(instanceDir, root, project) {
		// it is there, and nobody should have to prepare it again only to remove it
		fmt.Fprintf(stderr, "stackfork: the snapshot of %s is damaged, so what Docker has with its label goes\n", project)
		var volumes []string
		if volumes, err = agreedVolumes(project, instanceDir, agreed); err == nil {
			err = downByLabel(stderr, project, instanceDir, volumes)
		}
	} else {
		code, err = Execute(stdout, stderr, "down", root, branch, project, instanceDir, newBase, legacyBase, Options{Volumes: true, Agreed: agreed, Locked: true})
	}
	if err != nil || code != 0 {
		return code, err
	}
	if err := cleanProjectImages(project); err != nil {
		return 1, err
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
