package dashboard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/runs"
)

const (
	notInTheList  = "This environment is not in the list any more."
	runInProgress = "a run of this branch is in progress. Wait for its end, then try again"
)

// removeCommand deletes the volumes of an environment and what stackfork knows of it.
func removeCommand(project string) string {
	return "stackfork --instance " + project + " down --volumes --forget"
}

// handleRemove removes one environment with its data: POST /api/actions with the action
// remove. The native dialog names the branch, its volumes and the command, whatever the
// page said before. It streams like a Start, and goes on when the page is closed.
func (s *Server) handleRemove(w http.ResponseWriter, project string) {
	refuse := func(code int, msg string) { writeActionResult(w, code, actionResponse{Message: msg}) }
	inv, err := s.collect()
	if err != nil {
		refuse(http.StatusInternalServerError, err.Error())
		return
	}
	at := slices.IndexFunc(inv.Instances, func(i inventory.Instance) bool { return i.Project == project })
	if at < 0 {
		refuse(http.StatusNotFound, notInTheList)
		return
	}
	if !s.tryLockProject(project) {
		refuse(http.StatusConflict, stillRunning)
		return
	}
	defer s.unlockProject(project)
	defer s.acted()
	defer s.disk.old()
	lw, finish := stream(w, "removed "+appName(inv.Instances[at])+" "+inv.Instances[at].Branch)
	finish(s.remove(lw, inv.Instances[at]))
}

// remove asks, and then does what `down --volumes --forget` does. It deletes no volume
// that the dialog did not name.
func (s *Server) remove(lw *lineWriter, in inventory.Instance) error {
	dir, root, branch, _, err := s.resolveInstance(in.Project)
	if err != nil {
		return err
	}
	if runs.Busy(dir) {
		return errors.New(runInProgress)
	}
	ctx, cancel := context.WithTimeout(context.Background(), lastLook)
	volumes, err := lifecycle.ProjectVolumes(ctx, in.Project)
	cancel()
	if err == nil {
		err = confirm(removeText(in, volumes), "nothing was changed")
	}
	if err != nil {
		return err
	}
	s.doing.Store(in.Project, "Removing…")
	defer s.doing.Delete(in.Project)
	lw.approved()
	var out bytes.Buffer
	both := io.MultiWriter(lw, &out)
	code, err := lifecycle.Remove(both, both, root, branch, in.Project, dir, s.NewStateBase, s.LegacyStateBase, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), lastLook)
		defer cancel()
		return lifecycle.NoMoreVolumes(ctx, in.Project, volumes)
	})
	if err == nil && code != 0 {
		err = errors.New(lastLine(out.String(), fmt.Errorf("down exited with status %d", code)))
	}
	return err
}

// removeText is the question of the native dialog before a removal.
func removeText(in inventory.Instance, volumes []string) string {
	text := "Remove " + in.Branch + " of " + appName(in) + "?\n\n"
	switch len(volumes) {
	case 0:
		text += "It has no Docker volumes."
	case 1:
		text += "This deletes the volume " + volumes[0] + ". Its data is lost."
	default:
		text += "This deletes these volumes. Their data is lost.\n  " + strings.Join(volumes, "\n  ")
	}
	return text + "\n\n" + removeCommand(in.Project)
}
