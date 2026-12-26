package lifecycle

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
