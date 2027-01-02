//go:build enginevm

package apple

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
)

func TestCounterImageBuild(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "tmp"), 0700); err != nil {
		t.Fatal(err)
	}
	// visitapp imports the session protocol. Build from the checkout
	// while keeping the output, cache and temporary files private.
	path := filepath.Join(dir, "visitapp")
	cmd := fixtureCompiler(t.Context(), dir, path, "./testdata/visitapp")
	cmd.Dir = "."
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build visitapp: %v\n%s", err, out)
	}
	program, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := guest.LoadCounterImage(program); err != nil {
		t.Fatalf("counter digest %s: %v", digest(program), err)
	}
	program[len(program)/2] ^= 1
	if _, err := guest.LoadCounterImage(program); err == nil {
		t.Fatal("accepted a modified counter")
	}
}
