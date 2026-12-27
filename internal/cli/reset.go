package cli

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/identity"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/repos"
	"github.com/pedropinheiro75/stackfork/internal/runs"
	"github.com/pedropinheiro75/stackfork/internal/state"
)

// Reset throws one environment away and starts it from zero: StartEnv with
// StartOptions.Reset adds the `down` step below and forces prepare and an
// image rebuild. The code of the checkout is never changed beyond the
// fast-forward the sync step already does (design.md of add-env-reset).

// PreviewReset lists the Docker volumes of the checkout's instance, which
// `down --volumes` deletes. With sync it fetches the upstream too, changing no branch,
// to say if the code can be updated: a page that only shows the preview leaves it out.
func PreviewReset(ctx context.Context, checkout, newBase, legacyBase string, fromMain, sync bool) (lifecycle.ResetPreview, error) {
	toplevel, err := gitToplevel(checkout)
	if err != nil {
		return lifecycle.ResetPreview{}, fmt.Errorf("%s is not a git checkout", checkout)
	}
	root, err := identity.ResolvePath(toplevel)
	if err != nil {
		return lifecycle.ResetPreview{}, err
	}
	branch, err := currentBranch(root)
	if err != nil {
		return lifecycle.ResetPreview{}, err
	}
	project, instanceDir, err := checkoutInstance(root, branch, newBase, legacyBase)
	if err != nil {
		return lifecycle.ResetPreview{}, err
	}
	p := lifecycle.ResetPreview{Project: project, Branch: branch, Root: root, Volumes: []string{}}
	if fromMain { // every check runs before Docker is called or a file moves
		mp, err := mainRecipe(root, newBase, legacyBase)
		if err != nil {
			return p, err
		}
		p.FromMain, p.Recipe, p.Aside, p.Fingerprint = true, strings.Join(recipeArgs(mp.r), " "), mp.aside, mp.fp
	} else if m, _ := state.ReadManifest(filepath.Join(instanceDir, "manifest.json")); m != nil {
		if main := repos.MainRepoOf(root); main != "" {
			p.Gap = repos.RecipeGap(main, root, m.Files, manifestInstances(newBase, legacyBase)).Message(root)
		}
	}
	if sync {
		if res := syncRepo(root, 15*time.Second, false); res.Blocked {
			p.Blocked, p.Note = true, res.Line
		}
	}
	volumes, err := lifecycle.ProjectVolumes(ctx, project, instanceDir)
	p.Volumes = append(p.Volumes, volumes...) // never null in JSON
	return p, err
}

// recipeArgs are the prepare args of a borrowed recipe.
func recipeArgs(r *repos.SiblingRecipe) []string {
	args := fileArgs(r.Files)
	if r.EnvFile != "" {
		args = append(args, "--env-file", r.EnvFile)
	}
	return args
}

// mainPlan is what `reset --from-main` will do: the main checkout's
// recipe, the files it moves aside, and a fingerprint of both.
type mainPlan struct {
	r     *repos.SiblingRecipe
	aside []string
	fp    string
}

const errRecipeChanged = "main's recipe changed since you confirmed; open the dialog again"

// mainRecipe computes the plan of `reset --from-main` (improve-worktree-recipes
// D5): the main checkout's last prepare, usable in the linked worktree at
// root, and the files that move aside. It refuses the main checkout, a main
// checkout with no prepared instance, a recipe that cannot be reused and an
// unsafe move list, and calls no Docker.
func mainRecipe(root, newBase, legacyBase string) (*mainPlan, error) {
	main := repos.MainRepoOf(root)
	if resolved, err := identity.ResolvePath(main); main == "" || err != nil || resolved == root {
		return nil, errors.New("this is the main checkout; reset without --from-main")
	}
	r, err := repos.FindMainRecipe(main, root, manifestInstances(newBase, legacyBase))
	if err != nil {
		return nil, fmt.Errorf("the main checkout's recipe cannot be reused here: %w", err)
	}
	if r == nil {
		return nil, errors.New("the main checkout has no prepared instance; start it first")
	}
	aside, err := repos.AsideFiles(root, r)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(strings.Join(recipeArgs(r), "\x00") + "\n" + strings.Join(aside, "\x00")))
	return &mainPlan{r: r, aside: aside, fp: hex.EncodeToString(sum[:])}, nil
}

// resetDown is the `down` step of a reset: containers, networks and volumes
// go, and the seeded marker is cleared so the data step runs on the new
// database. An instance that was never prepared has nothing to remove. It deletes no
// volume that is not in approved, nil when nobody was asked.
func resetDown(rec *runs.Run, clearEnv bool, root, branch, project, instanceDir, newBase, legacyBase string, approved *lifecycle.ResetPreview) error {
	st := rec.Step("down", "down", "remove the containers and delete the volumes")
	if _, err := os.Stat(filepath.Join(instanceDir, "manifest.json")); err != nil {
		st.Skip("nothing prepared")
		return nil
	}
	w := st.Start()
	lock, err := state.AcquireLock(filepath.Join(instanceDir, ".lock"))
	if err != nil {
		st.End(err, 0)
		return err
	}
	defer lock.Release()
	opts := lifecycle.Options{Volumes: true}
	if approved != nil {
		if err := lifecycle.NoMoreVolumes(context.Background(), project, instanceDir, approved.Volumes); err != nil {
			st.End(err, 0)
			return err
		}
		opts.Agreed = &approved.Volumes
	}
	fmt.Fprintf(w, "removing %s with its volumes\n", project)
	code, err := lifecycle.Execute(w, w, "down", root, branch, project, instanceDir, newBase, legacyBase, opts)
	if err == nil && code != 0 {
		err = fmt.Errorf("down exited with status %d", code)
	}
	if err == nil {
		lifecycle.SetSeeded(instanceDir, nil)
		keepOrDropEnvOverrides(w, instanceDir, clearEnv)
	}
	st.End(err, code)
	return err
}

// keepOrDropEnvOverrides is the env override half of a reset (add-env-overrides
// D4): the overrides stay, and the log says how many, unless clearEnv drops them.
func keepOrDropEnvOverrides(w io.Writer, instanceDir string, clearEnv bool) {
	o, err := state.ReadEnvOverrides(instanceDir)
	if err != nil || o.Count() == 0 {
		return
	}
	n := o.Count()
	if !clearEnv {
		fmt.Fprintf(w, "keeping %d env overrides (stackfork env overrides --clear to drop)\n", n)
		return
	}
	o.Services = map[string]map[string]string{}
	if err := o.Write(instanceDir); err != nil {
		fmt.Fprintf(w, "could not drop the env overrides: %v\n", err)
		return
	}
	fmt.Fprintf(w, "dropped %d env overrides\n", n)
}

// resetPrepareArgs are the prepare args of a reset: the files and env file
// the instance was last prepared with, since that recipe is known to work,
// else the knowledge or adapter recipe like a first Start. Hostname, stable
// ports and secret references are kept by prepare itself, as in any re-prepare.
func resetPrepareArgs(root, main, instanceDir string) ([]string, error) {
	if m, _ := state.ReadManifest(filepath.Join(instanceDir, "manifest.json")); m != nil && len(m.Files) > 0 {
		args := fileArgs(m.Files)
		if m.EnvFile != nil {
			args = append(args, "--env-file", *m.EnvFile)
		}
		return args, knowledge.CheckPrepareArgs(args)
	}
	if k, _, err := knowledge.LoadFor(root, main); err != nil {
		return nil, err
	} else if k != nil {
		if args, err := knowledgePrepareArgs(k); args != nil || err != nil {
			return args, err
		}
	}
	return prepareArgs(root, main, instanceDir)
}

// resetStdin and resetIsTTY are the answers' source; tests replace them.
var (
	resetStdin io.Reader = os.Stdin
	resetIsTTY           = stdinIsTTY
)

func askYN(out io.Writer, in *bufio.Reader, question string) bool {
	fmt.Fprintf(out, "%s [y/N] ", question)
	line, _ := in.ReadString('\n')
	line = strings.TrimSpace(line)
	return strings.EqualFold(line, "y") || strings.EqualFold(line, "yes")
}

// approvedReset is the reset that a person agreed to, after they saw p.
func approvedReset(p lifecycle.ResetPreview) StartOptions {
	return StartOptions{Checkout: p.Root, Reset: true, Approved: &p, Current: p.Blocked, FromMain: p.FromMain, Fingerprint: p.Fingerprint}
}

// cmdReset is `stackfork reset [--yes] [--from-main]` for the checkout in checkout.
func cmdReset(stdout, stderr io.Writer, subArgs []string, checkout, newBase, legacyBase string, global []string) (int, error) {
	fs := newFlagSet(stdout, "reset")
	yes := fs.Bool("yes", false, "delete without asking, and go on with the current code when it cannot be updated")
	fromMain := fs.Bool("from-main", false, "rebuild this worktree from the main checkout's recipe: its untracked adapter files move to .stackfork-aside first")
	clearEnv := fs.Bool("clear-env", false, "also drop this instance's env overrides (they are kept by default)")
	if err := fs.Parse(subArgs); err != nil {
		return parseFailure(fs, err)
	}
	if fs.NArg() > 0 {
		return 2, fmt.Errorf("unexpected argument %q (see `stackfork reset --help`)", fs.Arg(0))
	}
	pv, err := PreviewReset(context.Background(), checkout, newBase, legacyBase, *fromMain, true)
	if err != nil {
		return 0, err
	}
	o := approvedReset(pv)
	if *yes { // nobody was asked: it takes what is there
		o.Current, o.Approved = true, nil
	} else {
		if !resetIsTTY() {
			return 2, errors.New("reset deletes this environment's data; pass --yes to confirm, or run it in a terminal")
		}
		in := bufio.NewReader(resetStdin)
		fmt.Fprintln(stdout, pv.Describe())
		if pv.Blocked {
			fmt.Fprintln(stdout, pv.Note)
		}
		if !askYN(stdout, in, "Delete and rebuild?") {
			fmt.Fprintln(stdout, "cancelled; nothing was changed")
			return 1, nil
		}
		if pv.Blocked {
			if !askYN(stdout, in, "Behind its upstream and blocked: reset with the current code?") {
				fmt.Fprintln(stdout, "cancelled; nothing was changed")
				return 1, nil
			}
		}
	}
	profiles, err := resolveProfileDirs(nil)
	if err != nil {
		return 0, err
	}
	o.NewStateBase, o.LegacyStateBase, o.Global, o.ProfileDirs, o.ClearEnv = newBase, legacyBase, global, profiles, *clearEnv
	return 0, StartEnv(stdout, stderr, o)
}
