package lifecycle

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// eachStateDir runs test on the current and the legacy state directory, with a plain name
// and with names that a pattern would read in another way. neighbour is state1, beside
// base, and the other state directory is missing.
func eachStateDir(t *testing.T, test func(t *testing.T, base, neighbour, newBase, legacyBase string)) {
	t.Helper()
	for _, name := range []string{"state", "state[1]", "state["} {
		for _, legacy := range []bool{false, true} {
			kind := "current"
			if legacy {
				kind = "legacy"
			}
			t.Run(name+" "+kind, func(t *testing.T) {
				parent := t.TempDir()
				base, absent := filepath.Join(parent, name), filepath.Join(parent, "absent")
				newBase, legacyBase := base, absent
				if legacy {
					newBase, legacyBase = absent, base
				}
				test(t, base, filepath.Join(parent, "state1"), newBase, legacyBase)
			})
		}
	}
}

// checkoutWithWorktree makes a main checkout and one worktree of it, as Git links them.
func checkoutWithWorktree(t *testing.T) (main, worktree string) {
	t.Helper()
	parent, err := identity.ResolvePath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	main, worktree = filepath.Join(parent, "app"), filepath.Join(parent, "topic")
	gitdir := filepath.Join(main, ".git", "worktrees", "topic")
	for _, dir := range []string{gitdir, worktree} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(worktree, ".git"), []byte("gitdir: "+gitdir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return main, worktree
}

// recordInstance writes the manifest of an instance of root that was prepared age ago. mark
// is in everything that it records.
func recordInstance(t *testing.T, base, dir, root, mark string, age time.Duration) {
	t.Helper()
	instanceDir, err := state.Dir(base, dir)
	if err != nil {
		t.Fatal(err)
	}
	envFile := mark + ".env"
	m := &state.Manifest{Project: dir, Root: root, Files: []string{mark + ".yaml"}, EnvFile: &envFile, Secrets: map[string]string{"TOKEN": "env:" + mark}}
	path := filepath.Join(instanceDir, "manifest.json")
	if err := state.WritePrivate(path, m); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

func TestRecipeFilesReadTheStateDirectoryLiterally(t *testing.T) {
	eachStateDir(t, func(t *testing.T, base, neighbour, newBase, legacyBase string) {
		root, _ := checkoutWithWorktree(t)
		recordInstance(t, neighbour, "a-decoy", root, "decoy", 0)
		if files, envFile := RecipeFiles(root, newBase, legacyBase); len(files) != 0 || envFile != "" {
			t.Errorf("only the neighbour has a recipe: got %q %q", files, envFile)
		}
		// Any directory name counts, and the first name wins: any is before any-b.
		recordInstance(t, base, "any-b", root, "second", 0)
		recordInstance(t, base, "any", root, "first", time.Hour)
		if files, envFile := RecipeFiles(root, newBase, legacyBase); !slices.Equal(files, []string{"first.yaml"}) || envFile != "first.env" {
			t.Errorf("got %q %q", files, envFile)
		}
	})
}

func TestManifestReferencesReadTheStateDirectoryLiterally(t *testing.T) {
	eachStateDir(t, func(t *testing.T, base, neighbour, newBase, legacyBase string) {
		main, worktree := checkoutWithWorktree(t)
		recordInstance(t, neighbour, "decoy-own", worktree, "decoy", 0)
		recordInstance(t, neighbour, "decoy-sibling", main, "decoy", 0)
		if own, sibling := manifestRefsFor(worktree, main, newBase, legacyBase); len(own) != 0 || len(sibling) != 0 {
			t.Errorf("only the neighbour has references: got %v %v", own, sibling)
		}
		// Any directory name counts, and the newest instance wins.
		recordInstance(t, base, "any-own", worktree, "own", time.Hour)
		recordInstance(t, base, "any-own-before", worktree, "before", 2*time.Hour)
		recordInstance(t, base, "any-sibling", main, "sibling", time.Hour)
		own, sibling := manifestRefsFor(worktree, main, newBase, legacyBase)
		if own["TOKEN"] != "env:own" || sibling["TOKEN"] != "env:sibling" {
			t.Errorf("got %v %v", own, sibling)
		}
	})
}
