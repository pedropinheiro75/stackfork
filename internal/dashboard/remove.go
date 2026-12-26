package dashboard

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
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
		refuse(http.StatusNotFound, "This environment is not in the list any more.")
		return
	}
	in := inv.Instances[at]
	if !s.tryLockProject(project) {
		refuse(http.StatusConflict, stillRunning)
		return
	}
	defer s.unlockProject(project)
	defer s.rescanAsync(false)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	lw, finish := stream(w, "removed "+appName(in)+" "+in.Branch)
	volumes, err := lifecycle.ProjectVolumes(ctx, project)
	if err == nil {
		err = confirm(removeText(in, volumes), "nothing was changed")
	}
	if err != nil {
		finish(err)
		return
	}
	s.doing.Store(project, "Removing…")
	defer s.doing.Delete(project)
	lw.approved()
	var out bytes.Buffer
	if err = s.execTo(ctx, io.MultiWriter(lw, &out), "stackfork", strings.Fields(removeCommand(project))[1:]); err != nil {
		err = errors.New(lastLine(out.String(), err))
	}
	finish(err)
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
