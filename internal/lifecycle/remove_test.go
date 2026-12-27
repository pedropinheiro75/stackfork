package lifecycle

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/state"
	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// What a reset and a removal delete is what Docker lists for the project, and the volumes
// without a name that its containers have. The words of Docker never come along: they can
// hold anything, and a page shows the error.
func TestProjectVolumes(t *testing.T) {
	id := strings.Repeat("9f", 32)
	const failed = "could not list the Docker volumes of sf-a: "
	for name, c := range map[string]struct {
		volumes, ps, err string
		want             []string
	}{
		"named and nameless": {"[ \"$*\" = 'volume ls --filter label=com.docker.compose.project=sf-a --format {{.Name}}' ] && printf 'sf-a_uploads\\nsf-a_data\\n'",
			`printf 'web\tsf-a_uploads,/Users/me/src\ndb\t` + id + `,sf-a_data\ndb\t` + id + `\n'`, "", []string{"sf-a_data", "sf-a_uploads", "db, without a name (9f9f9f9f9f9f)"}},
		"none":                  {"exit 0", "exit 0", "", nil},
		"a daemon that is gone": {"echo 'Cannot connect to the Docker daemon at unix:///x. Is the docker daemon running?' >&2; exit 1", "exit 0", failed + "Docker does not answer", nil},
		"a newer one":           {"echo 'failed to connect to the docker API at unix:///x' >&2; exit 1", "exit 0", failed + "Docker does not answer", nil},
		"other words":           {"echo 'op://vault/item/field TOKEN=abc' >&2; exit 1", "exit 0", failed + "exit status 1", nil},
		"containers unknown":    {"printf 'sf-a_data\\n'", "echo 'TOKEN=abc' >&2; exit 3", failed + "exit status 3", nil},
		"silence":               {"exec sleep 20", "exit 0", failed + "Docker does not answer", nil},
		"silence of a child":    {"sleep 20; exit 0", "exit 0", failed + "Docker does not answer", nil},
	} {
		t.Run(name, func(t *testing.T) {
			withDocker(t, `case "$1" in volume) `+c.volumes+` ;; ps) `+c.ps+` ;; *) exit 9 ;; esac`)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if strings.HasPrefix(name, "silence") {
				ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
			}
			defer cancel()
			began := time.Now()
			got, err := ProjectVolumes(ctx, "sf-a")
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

// A down of Compose leaves a volume that only an older snapshot had. It goes too, and when
// Docker keeps one, a person reads why.
func TestCleanProjectVolumes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_TEST_DIR", dir)
	const script = `echo "$*" >> "$DOCKER_TEST_DIR/asked"
case "$*" in
"volume ls -q --filter label=com.docker.compose.project=sf-a") cat "$DOCKER_TEST_DIR/volumes" ;;
"volume rm sf-a_busy") echo "Error response from daemon: remove sf-a_busy: volume is in use - [c1]" >&2; exit 1 ;;
esac`
	withDocker(t, script)
	set := func(volumes string) {
		t.Helper()
		os.Remove(filepath.Join(dir, "asked"))
		if err := os.WriteFile(filepath.Join(dir, "volumes"), []byte(volumes), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	asked := func() string { b, _ := os.ReadFile(filepath.Join(dir, "asked")); return string(b) }
	const ls = "volume ls -q --filter label=com.docker.compose.project=sf-a\n"
	var said strings.Builder
	set("")
	if err := cleanProjectVolumes(&said, "sf-a"); err != nil || asked() != ls || said.Len() != 0 {
		t.Errorf("nothing left: %v %q %q", err, asked(), said.String())
	}
	set("sf-a_old\nsf-a_older\n")
	if err := cleanProjectVolumes(&said, "sf-a"); err != nil || asked() != ls+"volume rm sf-a_old\nvolume rm sf-a_older\n" || !strings.Contains(said.String(), "removed the volume sf-a_old,") || !strings.Contains(said.String(), "removed the volume sf-a_older,") {
		t.Errorf("%v %q %q", err, asked(), said.String())
	}
	set("sf-a_busy\n")
	if err := cleanProjectVolumes(&said, "sf-a"); err == nil || err.Error() != "the volume sf-a_busy stays: Error response from daemon: remove sf-a_busy: volume is in use - [c1]" {
		t.Error(err)
	}
	withDocker(t, "exit 1")
	if err := cleanProjectVolumes(&said, "sf-a"); err == nil || err.Error() != "could not list the Docker volumes of sf-a: exit status 1" {
		t.Error(err)
	}
}

// Every project at once has the same volumes as one after the other.
func TestAllVolumes(t *testing.T) {
	id, other := strings.Repeat("9f", 32), strings.Repeat("1c", 32)
	withDocker(t, `case "$*" in
"volume ls --filter label=com.docker.compose.project --format"*) printf 'sf-b\tsf-b_data\nsf-a\tsf-a_uploads\nsf-a\tsf-a_data\n' ;;
"ps -a --no-trunc --filter label=com.docker.compose.project --format"*) printf 'sf-a\tweb\t/src,sf-a_uploads\nsf-a\tdb\t`+id+`,sf-a_data\nsf-a\tdb\t`+id+`\nsf-c\t\t`+other+`\nsf-d\tweb\t\n' ;;
"volume ls --filter label=com.docker.compose.project=sf-a "*) printf 'sf-a_uploads\nsf-a_data\n' ;;
"ps -a --no-trunc --filter label=com.docker.compose.project=sf-a "*) printf 'web\t/src,sf-a_uploads\ndb\t`+id+`,sf-a_data\ndb\t`+id+`\n' ;;
*) exit 9 ;; esac`)
	all, err := AllVolumes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if one, err := ProjectVolumes(t.Context(), "sf-a"); err != nil || fmt.Sprint(all["sf-a"]) != fmt.Sprint(one) || len(one) != 3 {
		t.Errorf("%s, and alone %s %v", all["sf-a"], one, err)
	}
	if !slices.Equal(all["sf-b"], []Volume{{Name: "sf-b_data"}}) || !slices.Equal(all["sf-c"], []Volume{{Name: other, Service: "a container"}}) || len(all["sf-d"]) != 0 {
		t.Errorf("%s", all)
	}
	if got := fmt.Sprint(all["sf-c"], all["sf-a"][2].Name == id); got != "[a container, without a name (1c1c1c1c1c1c)] true" {
		t.Error(got)
	}
	for _, script := range []string{"exit 1", `[ "$1" = volume ]`, `[ "$1" != volume ]`} {
		withDocker(t, script)
		if _, err := AllVolumes(t.Context()); err == nil || err.Error() != "could not list the Docker volumes: exit status 1" {
			t.Error(err)
		}
	}
}

func withDocker(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\n"+script+"\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A person agreed to lose some volumes. Fewer are fine, and one more is not.
func TestNoMoreVolumes(t *testing.T) {
	withDocker(t, `[ "$1" = volume ] && printf 'sf-a_data\nsf-a_new\n'; exit 0`)
	if err := NoMoreVolumes(t.Context(), "sf-a", []string{"sf-a_data", "sf-a_new", "sf-a_old"}); err != nil {
		t.Error(err)
	}
	if err := NoMoreVolumes(t.Context(), "sf-a", []string{"sf-a_data"}); err == nil || err.Error() != "more Docker volumes than you confirmed (sf-a_new)" {
		t.Errorf("%v", err)
	}
	if err := NoMoreVolumes(t.Context(), "sf-a", nil); err == nil {
		t.Error("the person was told that there is none")
	}
	withDocker(t, "exit 1")
	if err := NoMoreVolumes(t.Context(), "sf-a", []string{"sf-a_data", "sf-a_new"}); err == nil {
		t.Error("nobody knows what would go")
	}
}

// An environment runs when one of its containers or of its local apps does.
func TestRuns(t *testing.T) {
	dir := t.TempDir()
	runs := func(what, script string, want bool, wantErr string) {
		t.Helper()
		withDocker(t, `[ "$*" = "ps -q --filter label=com.docker.compose.project=sf-a --filter status=running" ] || exit 1
`+script)
		got, err := Runs(t.Context(), "sf-a", dir)
		if got != want || (err == nil) != (wantErr == "") || err != nil && err.Error() != wantErr {
			t.Errorf("%s: %v %v", what, got, err)
		}
	}
	runs("nothing", "", false, "")
	runs("a container", "echo c1", true, "")
	runs("nobody knows", "echo TOKEN=abc >&2; exit 3", false, "could not list the containers of sf-a: exit status 3")
	started, err := state.ProcStart(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	app := state.HostProc{PID: os.Getpid(), StartedAt: started, Cmdline: os.Args}
	for _, c := range []struct {
		what string
		app  state.HostProc
		want bool
	}{{"a local app", app, true}, {"one that ended", state.HostProc{PID: app.PID, StartedAt: "long ago", Cmdline: app.Cmdline}, false}} {
		if err := state.WritePrivate(filepath.Join(dir, "manifest.json"), state.Manifest{Project: "sf-a", HostProcs: map[string]state.HostProc{"web": c.app}}); err != nil {
			t.Fatal(err)
		}
		runs(c.what, "", c.want, "")
	}
}

// Without a snapshot each step has to work before the next one: what Docker keeps must not be
// forgotten, and another machine is none of this one's business.
func TestDownByLabel(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_TEST_DIR", dir)
	const script = `echo "$*" >> "$DOCKER_TEST_DIR/asked"
case "$1 $2" in
"context inspect") echo '[{"Endpoints":{"docker":{"Host":"'"$DOCKER_TEST_HOST"'"}}}]' ;;
"ps -a") [ "$DOCKER_TEST_FAILS" != ps ] || { echo "no answer" >&2; exit 1; }; echo c1; echo c2 ;;
"rm -f") [ "$DOCKER_TEST_FAILS" != rm ] || { echo "c2 is stuck" >&2; exit 1; } ;;
"volume ls") echo sf-a_data ;;
"volume rm") [ "$DOCKER_TEST_FAILS" != volume ] || { echo "it is in use" >&2; exit 1; } ;;
esac`
	withDocker(t, script)
	const local, ps, rm, volumes, volume = "context inspect\n", "ps -a -q --filter label=com.docker.compose.project=sf-a\n", "rm -f -v c1 c2\n",
		"volume ls -q --filter label=com.docker.compose.project=sf-a\n", "volume rm sf-a_data\n"
	const networks = "network ls --filter label=com.docker.compose.project=sf-a --format {{.Name}}\n"
	for fails, c := range map[string]struct{ err, asked string }{
		"":       {"", local + ps + rm + volumes + volume + networks},
		"ps":     {"could not list the containers of sf-a: no answer", local + ps},
		"rm":     {"a container of sf-a stays: c2 is stuck", local + ps + rm},
		"volume": {"the volume sf-a_data stays: it is in use", local + ps + rm + volumes + volume + networks},
		"far":    {"This skill operates on a local Docker daemon; select a local context first", local},
	} {
		os.Remove(filepath.Join(dir, "asked"))
		t.Setenv("DOCKER_TEST_FAILS", fails)
		t.Setenv("DOCKER_TEST_HOST", map[bool]string{true: "tcp://192.0.2.1:2376", false: "unix:///var/run/docker.sock"}[fails == "far"])
		err := downByLabel(io.Discard, "sf-a", t.TempDir())
		asked, _ := os.ReadFile(filepath.Join(dir, "asked"))
		if (err == nil) != (c.err == "") || err != nil && err.Error() != c.err || string(asked) != c.asked {
			t.Errorf("%q fails: %v\n%s", fails, err, asked)
		}
	}
}
