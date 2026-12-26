package inventory

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func lanesOf(repo string, main []string, forks ...string) map[string]int {
	var in []Instance
	for _, b := range main {
		in = append(in, Instance{Project: "sf-main-" + b, Repo: repo, Branch: b, IsMain: true})
	}
	for _, b := range forks {
		in = append(in, Instance{Project: "sf-" + b, Repo: repo, Branch: b})
	}
	slices.Reverse(in) // the order of the files on disk decides nothing
	setLanes(in)
	out := map[string]int{}
	for _, i := range in {
		out[i.Branch] = i.Lane
	}
	return out
}

// Every worktree knows its repository: under .worktrees, anywhere else, and after
// its folder is gone.
func TestMainCheckout(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, plain := filepath.Join(base, "acme"), filepath.Join(base, "plain")
	inside, outside := filepath.Join(repo, ".worktrees", "a"), filepath.Join(base, "outside")
	if err := os.MkdirAll(plain, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", repo},
		{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", "init"},
		{"-C", repo, "worktree", "add", "-q", "-b", "a", inside},
		{"-C", repo, "worktree", "add", "-q", "-b", "b", outside},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	for root, want := range map[string]string{repo: repo, inside: repo, outside: repo, filepath.Join(repo, ".worktrees", "gone"): repo, plain: "", filepath.Join(base, "gone"): ""} {
		if got := mainCheckout(root); got != want {
			t.Errorf("%s belongs to %q, want %q", root, got, want)
		}
	}
}

func TestLanes(t *testing.T) {
	four := lanesOf("acme", []string{"main"}, "feature/invoices", "fix/login", "spike/search", "chore/deps")
	seen := map[int]bool{}
	for b, lane := range four {
		if b != "main" {
			seen[lane] = true
		}
	}
	if four["main"] != 0 || len(seen) != Lanes || seen[0] {
		t.Errorf("four branches have four colours and main has none: %v", four)
	}

	// Alone, with others, or in another repository: the name picks the colour.
	alone := lanesOf("acme", nil, "fix/login")
	if two := lanesOf("billing", []string{"master"}, "fix/login"); two["fix/login"] != alone["fix/login"] || two["master"] != 0 || alone["fix/login"] == 0 {
		t.Errorf("the same branch in two repositories: %v and %v", alone, two)
	}

	// The fifth branch and the ones after it use the colours again, evenly.
	var many []string
	for i := range 3 * Lanes {
		many = append(many, fmt.Sprintf("feature/%02d", i))
	}
	uses := map[int]int{}
	for _, lane := range lanesOf("acme", nil, many...) {
		uses[lane]++
	}
	if want := map[int]int{1: 3, 2: 3, 3: 3, 4: 3}; !maps.Equal(uses, want) {
		t.Errorf("twelve branches: %v", uses)
	}

	// The ones that run or sleep choose first: a stopped branch is drawn in grey.
	in := []Instance{{Repo: "acme", Branch: "main", IsMain: true, State: StateStopped}}
	for i, b := range many {
		x := Instance{Repo: "acme", Project: "sf-" + b, Branch: b, State: StateStopped}
		switch i {
		case 2, 7:
			x.State = StateRunning
		case 9:
			x.Sleeping = true
		case 11:
			x.IdlePending = true
		}
		in = append(in, x)
	}
	setLanes(in)
	shown := map[int]bool{}
	for _, i := range in {
		if i.State == StateRunning || i.Sleeping || i.IdlePending {
			shown[i.Lane] = true
		}
	}
	if len(shown) != 4 {
		t.Errorf("four branches in sight have four colours: %v", shown)
	}

	// A stopped branch of the main checkout is no exception, whatever its name.
	in = []Instance{{Repo: "acme", Branch: "main", IsMain: true, State: StateRunning}, {Repo: "acme", Branch: "a-old", IsMain: true, State: StateStopped}}
	for _, b := range []string{"a", "b", "c", "d"} {
		in = append(in, Instance{Repo: "acme", Project: "sf-" + b, Branch: b, State: StateRunning})
	}
	setLanes(in)
	shown = map[int]bool{}
	for _, i := range in[2:] {
		shown[i.Lane] = true
	}
	if len(shown) != 4 || in[0].Lane != 0 || in[1].Lane == 0 {
		t.Errorf("four running branches next to a stopped one of the main checkout: %+v", in)
	}

	// A main checkout has an environment for each branch it had checked out.
	// Only one is the trunk: main, then master, then the first by name.
	if got := lanesOf("acme", []string{"develop", "main", "master"}); got["main"] != 0 || got["master"] == 0 || got["develop"] == 0 {
		t.Errorf("one trunk: %v", got)
	}
	if got := lanesOf("acme", []string{"release", "develop"}, "main"); got["develop"] != 0 || got["release"] == 0 || got["main"] == 0 {
		t.Errorf("a worktree is never the trunk: %v", got)
	}

	folder := []Instance{{Project: "sf-a", Branch: "none"}, {Project: "sf-b", Branch: "none"}}
	if setLanes(folder); folder[0].Lane != 0 || folder[1].Lane != 0 {
		t.Errorf("a folder without git stands alone: %+v", folder)
	}
}
