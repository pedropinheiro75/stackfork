package dashboard

import (
	"bytes"
	"cmp"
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

// remove asks, and then takes the environment away.
func (s *Server) remove(lw *lineWriter, in inventory.Instance) error {
	dir, _, _, _, err := s.resolveInstance(in.Project)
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
	return s.takeAway(lw, in, volumes, false)
}

// takeAway does what `down --volumes --forget` does. A person agreed to volumes, and it
// deletes no other one. With stopped it also leaves an environment that runs alone.
func (s *Server) takeAway(w io.Writer, in inventory.Instance, volumes []string, stopped bool) error {
	dir, root, branch, _, err := s.resolveInstance(in.Project)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	both := io.MultiWriter(w, &out)
	code, err := lifecycle.Remove(both, both, root, branch, in.Project, dir, s.NewStateBase, s.LegacyStateBase, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), lastLook)
		defer cancel()
		if stopped {
			if runs, err := lifecycle.Runs(ctx, in.Project, dir); err != nil || runs {
				return cmp.Or(err, errors.New("somebody started it since the question"))
			}
		}
		return lifecycle.NoMoreVolumes(ctx, in.Project, volumes)
	})
	if err == nil && code != 0 {
		err = errors.New(lastLine(out.String(), fmt.Errorf("down exited with status %d", code)))
	}
	return err
}

// handlePrune removes a group of environments with their data: POST /api/actions with the
// action prune, the group as the service, and in also the ones that the question named
// (askPrune). One that is not in the group any more stays, and so does one that is busy. The
// native dialog names the rest once more. It goes on when one of them fails, and when the
// page is closed.
func (s *Server) handlePrune(w http.ResponseWriter, req actionRequest) {
	refuse := func(code int, msg string) { writeActionResult(w, code, actionResponse{Message: msg}) }
	if req.Also == nil {
		refuse(http.StatusBadRequest, "the page did not say which environments")
		return
	}
	s.cache.stale()
	inv, err := s.collect()
	if err != nil {
		refuse(http.StatusInternalServerError, err.Error())
		return
	}
	group, _, err := s.ofScope(inv, req.Service)
	if err != nil {
		refuse(http.StatusConflict, err.Error())
		return
	}
	var list []inventory.Instance
	for _, in := range group {
		if slices.Contains(*req.Also, in.Project) && s.tryLockProject(in.Project) {
			defer s.unlockProject(in.Project)
			list = append(list, in)
		}
	}
	if len(list) == 0 {
		refuse(http.StatusConflict, "they changed since the question. Nothing was removed")
		return
	}
	defer s.acted()
	defer s.disk.old()
	lw, finish := stream(w, "removed "+plural(len(list), "environment"))
	switch n := len(*req.Also) - len(list); n {
	case 0:
	case 1:
		lw.note = ". One changed since the question, and was left alone"
	default:
		lw.note = fmt.Sprintf(". %d changed since the question, and were left alone", n)
	}
	finish(s.prune(lw, list, req.Service))
}

// prune asks, and then takes the environments away, one after the other. That can take
// minutes. One that somebody starts in the meantime stays, unless everything goes.
func (s *Server) prune(lw *lineWriter, list []inventory.Instance, scope string) error {
	ctx, cancel := context.WithTimeout(context.Background(), lastLook)
	volumes, err := lifecycle.AllVolumes(ctx)
	cancel()
	if err == nil {
		err = confirm(pruneText(list, volumes), "nothing was changed")
	}
	if err != nil {
		return err
	}
	for _, in := range list {
		s.doing.Store(in.Project, "Removing…")
		defer s.doing.Delete(in.Project)
	}
	lw.approved()
	var failed []string
	for _, in := range list {
		var agreed []string
		for _, v := range volumes[in.Project] {
			agreed = append(agreed, v.String())
		}
		if err := s.takeAway(io.Discard, in, agreed, scope != "all" && !in.Runs && !in.AppRuns); err != nil {
			failed = append(failed, longName(in)+": "+err.Error())
			fmt.Fprintf(lw, "%s was not removed: %s\n", longName(in), err)
		} else {
			fmt.Fprintf(lw, "%s removed\n", longName(in))
		}
		s.doing.Delete(in.Project)
		s.cache.stale() // the page reads it at once
	}
	if len(failed) == 0 {
		return nil
	}
	what := "not removed. "
	if len(list) > 1 {
		what = fmt.Sprintf("%d of %s not removed. ", len(failed), plural(len(list), "environment"))
	}
	return errors.New(what + strings.Join(failed, ". "))
}

// pruneText is the question of the native dialog before a group goes. That window has no
// place for a long list.
func pruneText(list []inventory.Instance, volumes map[string][]lifecycle.Volume) string {
	const most = 20
	text, n := "Remove "+plural(len(list), "environment")+"?\n", 0
	for i, in := range list {
		n += len(volumes[in.Project])
		if i < most {
			text += "\n" + longName(in)
		}
	}
	if len(list) > most {
		text += fmt.Sprintf("\nand %d more", len(list)-most)
	}
	switch n {
	case 0:
		return text + "\n\nNo data is lost: there are no Docker volumes."
	case 1:
		return text + "\n\nThis deletes 1 Docker volume. Its data is lost."
	}
	return text + fmt.Sprintf("\n\nThis deletes %d Docker volumes. Their data is lost.", n)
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
