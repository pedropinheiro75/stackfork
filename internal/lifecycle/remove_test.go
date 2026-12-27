package lifecycle

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// withSnapshot is the directory of an instance whose snapshot has these volumes.
func withSnapshot(t *testing.T, volumes ...string) string {
	t.Helper()
	dir, model := t.TempDir(), map[string]any{}
	for i, name := range volumes {
		model[fmt.Sprint("v", i)] = map[string]any{"name": name}
	}
	if err := state.WritePrivate(filepath.Join(dir, "compose.json"), map[string]any{"volumes": model}); err != nil {
		t.Fatal(err)
	}
	return dir
}

// What a reset and a removal delete is what Docker lists for the project, and the volumes
// without a name that its containers have. Compose deletes the ones of the snapshot by their
// name, also without a label, but one that a person named like them stays. The words of Docker
// never come along: they can hold anything, and a page shows the error.
func TestProjectVolumes(t *testing.T) {
	id := strings.Repeat("9f", 32)
	const failed = "could not list the Docker volumes of sf-a: "
	for name, c := range map[string]struct {
		volumes, ps, err string
		want             []string
	}{
		"named and nameless": {`case "$4 $5 $6" in
			"label=com.docker.compose.project=sf-a --format {{.Name}}") printf 'sf-a_uploads\nold\n' ;;
			"name=sf-a_ --format {{.Name}}") printf 'sf-a_uploads\nsf-a_data\nsf-a_backup\nxsf-a_data\n' ;;
			*) exit 1 ;; esac`,
			`printf 'web\tsf-a_uploads,/Users/me/src\ndb\t` + id + `,sf-a_data\ndb\t` + id + `\n'`, "", []string{"old", "sf-a_data", "sf-a_uploads", "db, without a name (9f9f9f9f9f9f)"}},
		"no names":              {`[ "$4" != name=sf-a_ ] || exit 1`, "exit 0", failed + "exit status 1", nil},
		"none":                  {"exit 0", "exit 0", "", nil},
		"a daemon that is gone": {"echo 'Cannot connect to the Docker daemon at unix:///x. Is the docker daemon running?' >&2; exit 1", "exit 0", failed + "Docker does not answer", nil},
		"a newer one":           {"echo 'failed to connect to the docker API at unix:///x' >&2; exit 1", "exit 0", failed + "Docker does not answer", nil},
		"other words":           {"echo 'op://vault/item/field TOKEN=abc' >&2; exit 1", "exit 0", failed + "exit status 1", nil},
		"containers unknown":    {"printf 'sf-a_data\\n'", "echo 'TOKEN=abc' >&2; exit 3", failed + "exit status 3", nil},
		"silence":               {"exec sleep 20", "exit 0", failed + "Docker does not answer", nil},
		"silence of a child":    {"sleep 20; exit 0", "exit 0", failed + "Docker does not answer", nil},
	} {
		t.Run(name, func(t *testing.T) {
			dir := withSnapshot(t, "sf-a_data", "sf-a_uploads", "sf-a_not_yet", "xsf-a_data")
			withDocker(t, `case "$1" in volume) `+c.volumes+` ;; ps) `+c.ps+` ;; *) exit 9 ;; esac`)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if strings.HasPrefix(name, "silence") {
				ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
			}
			defer cancel()
			began := time.Now()
			got, err := ProjectVolumes(ctx, "sf-a", dir)
			if took := time.Since(began); took > 10*time.Second {
				t.Errorf("a page waits for this, and it took %v", took)
			}
			if c.err == "" && err != nil || c.err != "" && (err == nil || err.Error() != c.err) {
				t.Errorf("%v, want %q", err, c.err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}

// A down of Compose leaves a volume that only an older snapshot had. It goes too, but not one
// that nobody agreed to. When Docker keeps one, a person reads why.
func TestCleanProjectVolumes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_TEST_DIR", dir)
	const script = `echo "$*" >> "$DOCKER_TEST_DIR/asked"
case "$*" in
"volume ls --filter label=com.docker.compose.project=sf-a --format {{.Name}}") cat "$DOCKER_TEST_DIR/volumes" ;;
"volume ls --filter name=sf-a_ --format {{.Name}}") cat "$DOCKER_TEST_DIR/volumes"; echo sf-a_copy ;;
"volume rm sf-a_busy") echo "Error response from daemon: remove sf-a_busy: volume is in use - [c1]" >&2; exit 1 ;;
esac`
	withDocker(t, script)
	instance := withSnapshot(t, "sf-a_copy", "sf-a_data")
	clean := func(volumes string, agreed ...string) (rm, said, failed string) {
		t.Helper()
		os.Remove(filepath.Join(dir, "asked"))
		if err := os.WriteFile(filepath.Join(dir, "volumes"), []byte(volumes), 0o600); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		if err := cleanProjectVolumes(&out, "sf-a", instance, agreed); err != nil {
			failed = err.Error()
		}
		b, _ := os.ReadFile(filepath.Join(dir, "asked"))
		for _, line := range strings.Split(string(b), "\n") {
			if name, ok := strings.CutPrefix(line, "volume rm "); ok {
				rm += name + " "
			}
		}
		return rm, out.String(), failed
	}
	rm, said, failed := clean("sf-a_old\n", "sf-a_older", "sf-a_old", "sf-a_copy", "db, without a name (9f9f9f9f9f9f)")
	if rm != "sf-a_copy sf-a_old " || failed != "" || said != "stackfork: removed the volume sf-a_copy, which the snapshot does not have\nstackfork: removed the volume sf-a_old, which the snapshot does not have\n" {
		t.Errorf("%q %q %q", rm, said, failed)
	}
	for _, agreed := range [][]string{nil, {"sf-a_copy"}} {
		if rm, said, failed := clean("sf-a_new\n", agreed...); rm != "" || said != "" || !strings.HasSuffix(failed, " came in the meantime, so it stays") {
			t.Errorf("%v: %q %q %q", agreed, rm, said, failed)
		}
	}
	if rm, _, failed := clean("sf-a_busy\n", "sf-a_busy", "sf-a_copy"); rm != "sf-a_busy " || failed != "the volume sf-a_busy stays: Error response from daemon: remove sf-a_busy: volume is in use - [c1]" {
		t.Errorf("%q %q", rm, failed)
	}
	// the ones of this moment count only when nobody was asked
	if now, err := agreedVolumes("sf-a", instance, nil); err != nil || !slices.Equal(now, []string{"sf-a_busy", "sf-a_copy"}) {
		t.Errorf("%q %v", now, err)
	}
	withDocker(t, "exit 1")
	if _, _, failed := clean(""); failed != "could not list the Docker volumes of sf-a: exit status 1" {
		t.Error(failed)
	}
	if one, err := agreedVolumes("sf-a", instance, &[]string{"sf-a_data"}); err != nil || !slices.Equal(one, []string{"sf-a_data"}) {
		t.Errorf("%q %v", one, err)
	}
}

// Nobody misses an image that stays because a container uses it. When Docker keeps one for
// another reason the environment stays in the list, so that a person can try again.
func TestCleanProjectImages(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_TEST_DIR", dir)
	const away = `{ echo "Cannot connect to the Docker daemon" >&2; exit 1; }`
	const conflict = `{ echo "conflict: unable to remove sf-a-web:dev" >&2; exit 1; }`
	for what, c := range map[string]struct{ ls, rm, again, users, err string }{
		"none":                 {ls: "true", rm: "exit 9"},
		"two":                  {ls: "echo sf-a-web:dev; echo sf-a-old:dev", rm: "true"},
		"one in use":           {ls: "echo sf-a-web:dev", rm: conflict, again: "echo sf-a-web:dev", users: "echo c1"},
		"one that went before": {ls: "echo sf-a-web:dev", rm: conflict, again: "true"},
		"one that stays":       {ls: "echo sf-a-web:dev", rm: conflict, again: "echo sf-a-web:dev", users: "true", err: "the image sf-a-web:dev stays: conflict: unable to remove sf-a-web:dev"},
		"no answer":            {ls: away, err: "could not list the images of sf-a: Cannot connect to the Docker daemon"},
		"no answer to the rm":  {ls: "echo sf-a-web:dev", rm: away, again: away, err: "could not list the images of sf-a: Cannot connect to the Docker daemon"},
	} {
		os.Remove(filepath.Join(dir, "rm"))
		withDocker(t, `case "$*" in
"image ls --filter label=com.docker.compose.project=sf-a --filter reference=sf-a-*:dev --format {{.Repository}}:{{.Tag}}") if [ -e "$DOCKER_TEST_DIR/rm" ]; then `+cmp.Or(c.again, "exit 9")+`; else `+c.ls+`; fi ;;
"image rm "*) echo "$*" >> "$DOCKER_TEST_DIR/rm"; `+cmp.Or(c.rm, "exit 9")+` ;;
"ps -a -q --filter ancestor=sf-a-web:dev") `+cmp.Or(c.users, "exit 9")+` ;;
*) exit 9 ;; esac`)
		err := cleanProjectImages("sf-a")
		if (err == nil) != (c.err == "") || err != nil && err.Error() != c.err {
			t.Errorf("%s: %v", what, err)
		}
		if rm, _ := os.ReadFile(filepath.Join(dir, "rm")); what == "two" && string(rm) != "image rm sf-a-web:dev sf-a-old:dev\n" {
			t.Errorf("%s: %q", what, rm)
		}
	}
}

// A copy of a database holds the lock for minutes, and what it wrote must not go right after
// its end. Most others hold it for a moment.
func TestLockSoon(t *testing.T) {
	old := lockPatience
	t.Cleanup(func() { lockPatience = old })
	path := filepath.Join(t.TempDir(), ".lock")
	held, err := state.TryLock(path)
	if err != nil {
		t.Fatal(err)
	}
	lockPatience = 100 * time.Millisecond
	if l, err := lockSoon(path); err == nil || err.Error() != "another command uses this environment. Wait for its end, then try again" {
		l.Release()
		t.Error(err)
	}
	lockPatience = 10 * time.Second
	time.AfterFunc(100*time.Millisecond, func() { held.Release() })
	l, err := lockSoon(path)
	if err != nil {
		t.Fatal(err)
	}
	if !state.Held(path) {
		t.Error("nobody holds it")
	}
	l.Release()
	if _, err := lockSoon(filepath.Join(path, "x")); err == nil {
		t.Error("there is no such folder")
	}
}

// Every project at once has the same volumes as one after the other.
func TestAllVolumes(t *testing.T) {
	id, other := strings.Repeat("9f", 32), strings.Repeat("1c", 32)
	withDocker(t, `case "$*" in
"volume ls --format"*) printf 'sf-b\tsf-b_data\nsf-a\tsf-a_uploads\n\tsf-a_data\n\tsf-a_backup\n\tdata\nshop\tshop_data\n' ;;
"ps -a --no-trunc --filter label=com.docker.compose.project --format"*) printf 'sf-a\tweb\t/src,sf-a_uploads\nsf-a\tdb\t`+id+`,sf-a_data\nsf-a\tdb\t`+id+`\nsf-c\t\t`+other+`\nsf-d\tweb\t\n' ;;
"volume ls --filter label=com.docker.compose.project=sf-a "*) echo sf-a_uploads ;;
"volume ls --filter name=sf-a_ "*) printf 'sf-a_uploads\nsf-a_data\nsf-a_backup\n' ;;
"ps -a --no-trunc --filter label=com.docker.compose.project=sf-a "*) printf 'web\t/src,sf-a_uploads\ndb\t`+id+`,sf-a_data\ndb\t`+id+`\n' ;;
*) exit 9 ;; esac`)
	dirs := map[string]string{"sf-a": withSnapshot(t, "sf-a_data", "sf-a_uploads"), "sf-b": withSnapshot(t), "sf-c": t.TempDir(), "sf-d": t.TempDir()}
	all, err := AllVolumes(t.Context(), dirs)
	if err != nil {
		t.Fatal(err)
	}
	if one, err := ProjectVolumes(t.Context(), "sf-a", dirs["sf-a"]); err != nil || fmt.Sprint(all["sf-a"]) != fmt.Sprint(one) || len(one) != 3 {
		t.Errorf("%s, and alone %s %v", all["sf-a"], one, err)
	}
	if !slices.Equal(all["sf-b"], []Volume{{Name: "sf-b_data"}}) || !slices.Equal(all["sf-c"], []Volume{{Name: other, Service: "a container"}}) || len(all["sf-d"]) != 0 {
		t.Errorf("%s", all)
	}
	if len(all) != len(dirs) {
		t.Errorf("nobody asked about %s", all)
	}
	if got := fmt.Sprint(all["sf-c"], all["sf-a"][2].Name == id); got != "[a container, without a name (1c1c1c1c1c1c)] true" {
		t.Error(got)
	}
	for _, script := range []string{"exit 1", `[ "$1" = volume ]`, `[ "$1" != volume ]`} {
		withDocker(t, script)
		if _, err := AllVolumes(t.Context(), dirs); err == nil || err.Error() != "could not list the Docker volumes: exit status 1" {
			t.Error(err)
		}
	}
}

func withDocker(t *testing.T, script string) {
	t.Helper()
	t.Setenv("DOCKER_HOST", "") // of whoever runs the test: with one, nobody asks for the context
	t.Setenv("DOCKER_CONTEXT", "")
	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\n"+script+"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A person agreed to lose some volumes. Fewer are fine, and one more is not.
func TestNoMoreVolumes(t *testing.T) {
	withDocker(t, `[ "$1" = volume ] && printf 'sf-a_data\nsf-a_new\n'; exit 0`)
	if err := NoMoreVolumes(t.Context(), "sf-a", t.TempDir(), []string{"sf-a_data", "sf-a_new", "sf-a_old"}); err != nil {
		t.Error(err)
	}
	if err := NoMoreVolumes(t.Context(), "sf-a", t.TempDir(), []string{"sf-a_data"}); err == nil || err.Error() != "more Docker volumes than you confirmed (sf-a_new)" {
		t.Errorf("%v", err)
	}
	if err := NoMoreVolumes(t.Context(), "sf-a", t.TempDir(), nil); err == nil {
		t.Error("the person was told that there is none")
	}
	withDocker(t, "exit 1")
	if err := NoMoreVolumes(t.Context(), "sf-a", t.TempDir(), []string{"sf-a_data", "sf-a_new"}); err == nil {
		t.Error("nobody knows what would go")
	}
}

// The labels say what goes only for an instance whose manifest is really its own. The name of
// the project comes from the checkout and the branch.
func TestOwnManifest(t *testing.T) {
	root := t.TempDir()
	project, err := identity.ProjectName(root, "fix/login")
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := identity.LegacyProjectName(root, "fix/login")
	if err != nil {
		t.Fatal(err)
	}
	for what, c := range map[string]struct {
		m       state.Manifest
		project string
		want    bool
	}{
		"its own":          {state.Manifest{Project: project, Root: root, Branch: "fix/login"}, project, true},
		"an old one":       {state.Manifest{Project: legacy, Root: root, Branch: "fix/login"}, legacy, true},
		"another branch":   {state.Manifest{Project: project, Root: root, Branch: "main"}, project, false},
		"another checkout": {state.Manifest{Project: project, Root: root + "-2", Branch: "fix/login"}, project, false},
		"another project":  {state.Manifest{Project: "sf-b", Root: root, Branch: "fix/login"}, project, false},
	} {
		dir := t.TempDir()
		if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), c.m); err != nil {
			t.Fatal(err)
		}
		if got := ownManifest(dir, root, c.project); got != c.want {
			t.Errorf("%s: %v", what, got)
		}
	}
	if ownManifest(t.TempDir(), root, project) {
		t.Error("there is no manifest")
	}
}

// Without a snapshot each step has to work before the next one: what Docker keeps must not be
// forgotten, and another machine is none of this one's business. A container that stackfork
// did not make stays.
func TestDownByLabel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_TEST_DIR", dir)
	const script = `printf '%s\n' "$*" >> "$DOCKER_TEST_DIR/asked"
case "$1 $2" in
"context inspect") echo '[{"Endpoints":{"docker":{"Host":"'"$DOCKER_TEST_HOST"'"}}}]' ;;
"ps -a") [ "$DOCKER_TEST_FAILS" != ps ] || { echo "no answer" >&2; exit 1; }; [ "$DOCKER_TEST_FAILS" != none ] || { printf 'foreign\t\n'; exit 0; }; printf 'c1\t/work/a\nforeign\t\nc2\t/work/a\n' ;;
"rm -f") [ "$DOCKER_TEST_FAILS" != rm ] || { echo "c2 is stuck" >&2; exit 1; } ;;
"volume ls") echo sf-a_data ;;
"volume rm") [ "$DOCKER_TEST_FAILS" != volume ] || { echo "it is in use" >&2; exit 1; } ;;
esac`
	withDocker(t, script)
	const local, ps, rm, volume = "context inspect\n", `ps -a --filter label=com.docker.compose.project=sf-a --format {{.ID}}{{"\t"}}{{.Label "io.stackfork.root"}}{{.Label "io.isolated-dev.root"}}` + "\n", "rm -f -v c1 c2\n", "volume rm sf-a_data\n"
	const volumes = "volume ls --filter label=com.docker.compose.project=sf-a --format {{.Name}}\n"
	const networks = "network ls --filter label=com.docker.compose.project=sf-a --format {{.Name}}\n"
	for fails, c := range map[string]struct{ err, asked string }{
		"":       {"", local + ps + rm + volumes + volume + networks},
		"none":   {"", local + ps + volumes + volume + networks},
		"ps":     {"could not list the containers of sf-a: no answer", local + ps},
		"rm":     {"a container of sf-a stays: c2 is stuck", local + ps + rm},
		"volume": {"the volume sf-a_data stays: it is in use", local + ps + rm + volumes + volume + networks},
		"far":    {"This skill operates on a local Docker daemon; select a local context first", local},
	} {
		os.Remove(filepath.Join(dir, "asked"))
		t.Setenv("DOCKER_TEST_FAILS", fails)
		t.Setenv("DOCKER_TEST_HOST", map[bool]string{true: "tcp://192.0.2.1:2376", false: "unix:///var/run/docker.sock"}[fails == "far"])
		err := downByLabel(io.Discard, "sf-a", t.TempDir(), []string{"sf-a_data"})
		asked, _ := os.ReadFile(filepath.Join(dir, "asked"))
		if (err == nil) != (c.err == "") || err != nil && err.Error() != c.err || string(asked) != c.asked {
			t.Errorf("%q fails: %v\n%s", fails, err, asked)
		}
	}
}
