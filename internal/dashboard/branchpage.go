package dashboard

import (
	"bytes"
	"cmp"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/runs"
)

// A branch has a page of its own: what it is and does now (overview), its logs, its
// variables, its runs, and one run. The address is #environment/PROJECT,
// /logs[/SERVICE], /variables[/SERVICE], /runs and /runs/ID. As for the list, the server
// writes the parts of the page for every poll (GET /fragments/environment). branch.js
// draws the measures, logs.js the logs and variables.js the variables.

// branchPage is what one of its tabs shows.
type branchPage struct {
	branchRow
	Tab  string // overview, logs, variables, runs or run
	Mode string
	Runs []runRow // newest first
	Run  *runRow  // the run of the tab run
	Vars []varService
}

// handleBranchFragment serves GET /fragments/environment?project=P&tab=T[&run=N].
func (s *Server) handleBranchFragment(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	inv, err := s.cardInventory()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	at := slices.IndexFunc(inv.Instances, func(i inventory.Instance) bool { return i.Project == q.Get("project") })
	if at < 0 {
		http.Error(w, "no such environment", http.StatusNotFound)
		return
	}
	in := inv.Instances[at]
	p := branchPage{branchRow: branchRow{Instance: in, Commands: cliCommands(in)}, Tab: q.Get("tab"), Mode: lifecycle.PlanMode(in.Root, mainOf(in))}
	if dir, _, _, info, err := s.resolveInstance(in.Project); err == nil {
		list, _ := runs.List(dir) //nolint:errcheck // a folder without runs
		p.Runs = runRows(list)
		if p.Tab == "variables" {
			containers, apps := lifecycle.EnvTargets(dir, info)
			p.Vars = varServices(in, containers, apps)
		}
	}
	switch p.Tab {
	case "overview", "logs", "variables", "runs":
	case "run":
		id, _ := strconv.Atoi(q.Get("run"))
		at := slices.IndexFunc(p.Runs, func(r runRow) bool { return r.ID == id })
		if at < 0 {
			http.Error(w, "no such run", http.StatusNotFound)
			return
		}
		p.Run = &p.Runs[at]
	default:
		http.Error(w, "tab must be overview, logs, variables, runs or run", http.StatusBadRequest)
		return
	}
	var b bytes.Buffer
	if err := indexTemplate.ExecuteTemplate(&b, "branch-parts", p); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b.Bytes()) //nolint:errcheck // client gone
}

// Row is the branch as the list has it, for the templates that the two share.
func (p branchPage) Row() branchRow { return p.branchRow }

// First is the button that the head of the page fills: what to do first, or
// Open App when the branch only runs. The others are icons.
func (p branchPage) First() *rowButton {
	for _, b := range p.Buttons() {
		if b.Word || b.ID == inventory.ActOpen {
			return &b
		}
	}
	return nil
}

func (p branchPage) Rest() []rowButton {
	first := p.First()
	return slices.DeleteFunc(p.Buttons(), func(b rowButton) bool { return first != nil && b == *first })
}

// Lost is a branch with no services to name: its folder is gone, or its record
// cannot be read.
func (p branchPage) Lost() bool {
	return p.Root == "" || p.State == inventory.StateMissingCheckout
}

// Where says how many services run in Docker and how many on this machine.
func (p branchPage) Where() string {
	docker, host := 0, 0
	for _, s := range p.Services {
		if s.Host != nil {
			host++
		} else {
			docker++
		}
	}
	switch {
	case host == 0:
		return fmt.Sprintf("%d in Docker", docker)
	case docker == 0:
		return fmt.Sprintf("%d on this machine", host)
	}
	return fmt.Sprintf("%d in Docker, %d on this machine", docker, host)
}

// envName is the name of a service for its variables: a local app has no host: there
// (lifecycle.EnvTargets).
func envName(s inventory.Service) string { return strings.TrimPrefix(s.Name, "host:") }

// varService is a service on the tab of the variables.
type varService struct {
	Name, Kind string
	Runs       bool // a save starts it again at once
}

// varServices are the services that a save acts on (lifecycle.EnvTargets). Of a
// container and a local app with one name only one is a target.
func varServices(in inventory.Instance, containers, apps []string) []varService {
	var out []varService
	add := func(targets []string, isApp bool) {
		for _, name := range targets {
			v := varService{Name: name}
			if isApp {
				v.Kind = "host"
			}
			for _, s := range in.Services {
				if envName(s) == name && strings.HasPrefix(s.Name, "host:") == isApp {
					v.Kind = s.Logo()
					v.Runs = slices.Contains([]string{"running", "starting", "restarting", "paused"}, s.State)
				}
			}
			out = append(out, v)
		}
	}
	add(containers, false)
	add(apps, true)
	slices.SortFunc(out, func(a, b varService) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// LastStart is the newest run that started the branch.
func (p branchPage) LastStart() *runRow {
	for i, r := range p.Runs {
		if r.Kind() == "start" {
			return &p.Runs[i]
		}
	}
	return nil
}

// runRow is one run: a line in the list of runs, and the page of the run.
type runRow struct {
	*runs.Run
	Before []runRow // the runs before it, at most three
}

func runRows(list []*runs.Run) []runRow {
	rows := make([]runRow, len(list))
	for i, r := range list {
		rows[i] = runRow{Run: r}
	}
	for i := range rows {
		rows[i].Before = rows[i+1 : min(i+4, len(rows))]
	}
	return rows
}

// Verb is the name of what the run did, as everywhere else.
func (r runRow) Verb() string {
	return inventory.LastRun{Trigger: r.Trigger, Command: r.Command}.Verb()
}

// From says who or what asked for the run, after its verb: Live run for 2 commits
// from origin/main.
func (r runRow) From() string {
	if c := r.Cause; c != nil {
		switch {
		case c.Cleanup != nil && c.Cleanup.PR > 0:
			return fmt.Sprintf("after #%d was merged", c.Cleanup.PR)
		case c.Cleanup != nil:
			return "after " + c.Cleanup.Branch + " was merged"
		case c.Upstream != nil:
			return "for " + plural(c.Upstream.Commits, "commit") + " from " + c.Upstream.Ref
		case len(c.PlanChanged) > 0:
			return "after the startup plan changed"
		}
	}
	switch r.Trigger {
	case TriggerDashboard:
		return "from the dashboard"
	case TriggerResume:
		return "after Docker came back"
	case lifecycle.CascadeTrigger:
		return "after a service it needs stopped"
	case lifecycle.TriggerProxy:
		return "after the proxy changed"
	case "live":
		return "from live mode"
	}
	return "from the terminal"
}

// Chip is the result of the run, with the step that it stopped at.
func (r runRow) Chip() chipView {
	at := func(word string) string {
		if s := r.FailedStep(); s != "" {
			return word + " at " + s
		}
		return word
	}
	switch r.Outcome {
	case runs.Succeeded:
		return chipView{Class: "ok", Glyph: glyphOK, Label: "Succeeded"}
	case runs.Failed:
		return chipView{Class: "failed", Glyph: glyphFailed, Label: at("Failed"), Title: r.Error}
	case runs.Interrupted:
		return chipView{Class: "attention", Glyph: glyphPartial, Label: at("Interrupted"), Title: r.Error}
	}
	for i, s := range r.Steps {
		if s.State == runs.StepRunning {
			return chipView{Class: "busy", Glyph: glyphBusy, Label: fmt.Sprintf("Step %d of %d", i+1, len(r.Steps)), Title: s.ID}
		}
	}
	return chipView{Class: "busy", Glyph: glyphBusy, Label: "Running"}
}

// Kind is the filter that the run belongs to. A reset and a resume start the
// branch too.
func (r runRow) Kind() string {
	switch r.Verb() {
	case "Live run":
		return "live"
	case "Start", "Reset", "Resume":
		return "start"
	}
	return ""
}

// Bad is a run that did not end well.
func (r runRow) Bad() bool { return r.Outcome == runs.Failed || r.Outcome == runs.Interrupted }

// Took is empty when nobody knows: the process of the run died.
func (r runRow) Took() string {
	if r.EndedAt.IsZero() {
		return ""
	}
	return durText(r.DurationMS)
}

// Since is when a run that runs now started, in milliseconds. It is zero for one
// that ended.
func (r runRow) Since() int64 {
	if r.Outcome != runs.Running {
		return 0
	}
	return r.StartedAt.UnixMilli()
}

func (r runRow) When() string { return ago(r.StartedAt) }

// runStep is one step of a run.
type runStep struct {
	*runs.Step
	Last bool
	Live bool // the run did not end: what is not done yet can still come
}

func (r runRow) Line() []runStep {
	out := make([]runStep, len(r.Steps))
	for i, s := range r.Steps {
		out[i] = runStep{Step: s, Last: i == len(r.Steps)-1, Live: r.Outcome == runs.Running}
	}
	return out
}

// Node is how the drawing shows the step: done, failed, stopped, busy or open.
func (s runStep) Node() string {
	switch {
	case s.State == runs.Succeeded:
		return "done"
	case s.State == runs.Failed && s.Reason == "interrupted":
		return "stopped"
	case s.State == runs.Failed:
		return "failed"
	case s.State == runs.StepRunning:
		return "busy"
	}
	return "open"
}

// Word is the state of the step when it is not simply done.
func (s runStep) Word() chipView {
	switch s.Node() {
	case "failed":
		c := chipView{Class: "failed", Glyph: glyphFailed, Label: "Failed", Title: s.Reason}
		if s.ExitCode != nil {
			c.Label = fmt.Sprintf("Exit %d", *s.ExitCode)
		}
		return c
	case "stopped":
		return chipView{Class: "attention", Glyph: glyphPartial, Label: "Interrupted"}
	case "busy":
		return chipView{Class: "busy", Glyph: glyphBusy, Label: "Running"}
	case "open":
		c := chipView{Class: "off", Glyph: glyphOff, Label: "Not reached"}
		if s.State == runs.Skipped {
			c.Label, c.Title = "Skipped", s.Reason
		} else if s.Live {
			c.Label = "Waiting"
		}
		return c
	}
	return chipView{}
}

// Said is the state of the step in a word, for everybody who does not see the
// drawing. Word leaves out the one that needs no word next to the drawing.
func (s runStep) Said() string { return cmp.Or(s.Word().Label, "Succeeded") }

// Why is the reason of a step that was skipped.
func (s runStep) Why() string {
	if s.State != runs.Skipped {
		return ""
	}
	return s.Reason
}

func (s runStep) Took() string {
	if s.StartedAt.IsZero() || s.EndedAt.IsZero() {
		return ""
	}
	return durText(s.DurationMS)
}

// Since is as the one of a run.
func (s runStep) Since() int64 {
	if s.State != runs.StepRunning {
		return 0
	}
	return s.StartedAt.UnixMilli()
}

// Hint explains the exit codes that say more than "it failed".
func (s runStep) Hint() string {
	if s.ExitCode == nil {
		return ""
	}
	return map[int]string{
		126: "Exit 126 means that the command exists but cannot be executed.",
		127: "Exit 127 means that a command was not found.",
		137: "Exit 137 means that the process was killed. Often the machine ran out of memory.",
	}[*s.ExitCode]
}

// HasLog says that the step wrote something.
func (s runStep) HasLog() bool { return s.Log != "" }

// RunPills are the filters of the runs. One without a run is not offered.
func (p branchPage) RunPills() []filterPill {
	pills := []filterPill{{Key: "all", Label: "All", N: len(p.Runs)}, {Key: "start", Label: "Starts"}, {Key: "live", Label: "Live"}, {Key: "bad", Label: "Failed"}}
	for _, r := range p.Runs {
		for i := range pills {
			if pills[i].Key == r.Kind() || pills[i].Key == "bad" && r.Bad() {
				pills[i].N++
			}
		}
	}
	return slices.DeleteFunc(pills, func(f filterPill) bool { return f.N == 0 })
}

// usedBy is a service on the page of its branch.
func usedBy(b branchRow, s inventory.Service) serviceRow {
	r := serviceOf(b, s)
	r.Use = true
	return r
}

// branchButton is an action of a branch with its look: the row, the head of the
// page and a notice have the same ones.
type branchButton struct {
	B     branchRow
	A     rowButton
	Class string
}

func buttonOf(b branchRow, a rowButton, class string) branchButton {
	a.Word = strings.HasPrefix(class, "btn")
	return branchButton{b, a, class}
}

// retryButton repeats a run that failed, in its notice and on its page.
type retryButton struct {
	B     branchRow
	Run   runView
	Class string
}

func retryOf(b branchRow, r *runView, class string) retryButton { return retryButton{b, *r, class} }
