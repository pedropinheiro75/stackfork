package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
)

// ResetPreview is what a reset would do, for the confirmation of the CLI and
// of the dashboard. Nothing in it changes the checkout or the environment.
type ResetPreview struct {
	Project string   `json:"project"`
	Branch  string   `json:"branch"`
	Root    string   `json:"root"`
	Volumes []string `json:"volumes"`
	// Blocked: the checkout is behind its upstream and cannot be fast-forwarded
	// without touching local work; a reset would use the current code.
	Blocked bool   `json:"blocked"`
	Note    string `json:"note,omitempty"` // the sync line to show when Blocked
	// Gap is the recipe-gap warning of a linked worktree whose recorded
	// Compose files lack one the main checkout uses; empty when none.
	Gap string `json:"gap,omitempty"`
	// FromMain: the reset rebuilds the worktree from the main checkout's
	// recipe (Recipe, as prepare args); Aside lists the untracked files it
	// moves to .stackfork-aside first.
	FromMain bool     `json:"from_main,omitempty"`
	Recipe   string   `json:"recipe,omitempty"`
	Aside    []string `json:"aside,omitempty"`
	// Fingerprint identifies the recipe and the move list the person
	// confirmed; the run refuses when they changed (improve-worktree-recipes I2).
	Fingerprint string `json:"fingerprint,omitempty"`
}

// Describe is the text both confirmations show.
func (p ResetPreview) Describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Reset the environment of %s (%s)?\n", p.Project, p.Branch)
	if len(p.Volumes) == 0 {
		b.WriteString("No Docker volumes exist for it; containers and images are rebuilt.")
	} else {
		b.WriteString("These Docker volumes and their data will be deleted:\n  " + strings.Join(p.Volumes, "\n  "))
	}
	if p.FromMain {
		fmt.Fprintf(&b, "\nUses the main checkout's recipe: %s", p.Recipe)
		if len(p.Aside) == 0 {
			b.WriteString("\nNo untracked adapter files need to move aside.")
		} else {
			b.WriteString("\nMoves these untracked files aside to .stackfork-aside/<UTC time>/ (nothing is deleted):\n  " + strings.Join(p.Aside, "\n  "))
		}
	}
	b.WriteString("\nYour code is not touched.")
	if p.Gap != "" {
		b.WriteString("\n" + p.Gap)
	}
	if p.Blocked {
		b.WriteString("\nThe checkout is behind its upstream and has local work, so it cannot be updated: the reset will use the current code.")
	}
	return b.String()
}

// ProjectVolumes lists the Docker volumes of one instance, which `down --volumes`
// deletes: the label filter is exact on the value, and the project name is unique to
// the instance.
func ProjectVolumes(ctx context.Context, project string) ([]string, error) {
	out, err := exec.CommandContext(ctx, "docker", "volume", "ls", "--filter", "label=com.docker.compose.project="+project, "--format", "{{.Name}}").Output()
	if err != nil {
		if exit := new(exec.ExitError); ctx.Err() != nil {
			err = errors.New("Docker does not answer")
		} else if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			err = errors.New(strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, fmt.Errorf("could not list the Docker volumes of %s: %w", project, err)
	}
	v := strings.Fields(string(out))
	sort.Strings(v)
	return v, nil
}
