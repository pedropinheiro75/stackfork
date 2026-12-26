package lifecycle

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/testsupport"
)

// What a reset and a removal delete is what Docker lists for the project. When it does
// not say, the error has its own words: a page shows them.
func TestProjectVolumes(t *testing.T) {
	for name, c := range map[string]struct {
		script, err string
		want        []string
	}{
		"some": {"[ \"$*\" = 'volume ls --filter label=com.docker.compose.project=sf-a --format {{.Name}}' ] && printf 'sf-a_uploads\\nsf-a_data\\n'", "", []string{"sf-a_data", "sf-a_uploads"}},
		"none": {"exit 0", "", nil},
		"an error": {"echo 'Cannot connect to the Docker daemon' >&2; exit 1",
			"could not list the Docker volumes of sf-a: Cannot connect to the Docker daemon", nil},
		"an error without words": {"exit 3", "could not list the Docker volumes of sf-a: exit status 3", nil},
		"silence":                {"exec sleep 20", "could not list the Docker volumes of sf-a: Docker does not answer", nil},
	} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			testsupport.FakeExe(t, filepath.Join(bin, "docker"), "#!/bin/sh\n"+c.script+"\n")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			if name == "silence" {
				ctx, cancel = context.WithTimeout(context.Background(), 300*time.Millisecond)
			}
			defer cancel()
			got, err := ProjectVolumes(ctx, "sf-a")
			if c.err == "" && err != nil || c.err != "" && (err == nil || err.Error() != c.err) {
				t.Errorf("%v, want %q", err, c.err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("%q, want %q", got, c.want)
			}
		})
	}
}
