package dashboard

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
)

// Processes lists what stackfork runs outside Docker: the local apps of every branch.
// The rows come from the same inventory as the branches, and so does what counts as a
// problem. The parts go with the ones of Environments, in each poll.

// procPage is the list with the numbers around it.
type procPage struct {
	Total, Running int
	Groups         []procGroup
	Use            string // what the apps that run use together; "" when nobody measured one
}

// procGroup is one part of the list. A finished command never counts as a problem.
type procGroup struct {
	Key, Label, Dot, Note string
	Rows                  []procRow
}

// procRow is one local app and the branch it belongs to.
type procRow struct {
	serviceRow
	Branch branchRow
	State  chipView
	At     int // its place in the order of Environments
}

var procGroups = []procGroup{
	{Key: "running", Label: "Running", Dot: "ok"},
	{Key: "problems", Label: "Problems", Dot: "failed", Note: "Servers that ended by themselves or do not answer."},
	{Key: "stopped", Label: "Stopped", Dot: "stopped"},
	{Key: "finished", Label: "Finished", Dot: "off", Note: "Commands that ended. They never count as a problem."},
}

// processesOf builds the list. The order is the one of Environments.
func processesOf(repos []repoTree, now time.Time) procPage {
	p := procPage{}
	by := map[string][]procRow{}
	var rss int64
	var cpu float64
	measured := 0
	for _, r := range repos {
		for _, b := range slices.Concat(r.Rows, r.Folded) {
			services, wrong := b.Services, inventory.AppProblems(b.Services)
			if len(b.Stray) > 0 { // no branch needs them any more, and one can still run
				services = b.Stray
			}
			for _, s := range services {
				if s.Host == nil {
					continue
				}
				row := procRow{serviceRow: serviceOf(b, s), Branch: b, State: procState(s, wrong[s.Label], now), At: p.Total}
				row.Gone = len(b.Stray) > 0
				key := "stopped"
				switch {
				case wrong[s.Label]:
					key, row.Word = "problems", true
				case !row.Down():
					key = "running"
				case s.Host.Finished():
					key = "finished"
				case row.Gone:
					row.State.Title = "Its branch or its folder is gone"
				case slices.ContainsFunc(b.Services, func(c inventory.Service) bool { return c.Name == s.Label }): // an app is host:NAME
					row.State.Title = "The container " + s.Label + " does its work"
				}
				by[key] = append(by[key], row)
				p.Total++
				if !row.Down() {
					p.Running++
				}
				if s.Host.Measured {
					measured, rss, cpu = measured+1, rss+s.Host.RSSBytes, cpu+s.Host.CPUPercent
				}
			}
		}
	}
	for _, g := range procGroups {
		if g.Rows = by[g.Key]; len(g.Rows) > 0 {
			p.Groups = append(p.Groups, g)
		}
	}
	if measured > 0 {
		verb, each := " use ", " Each number adds up the process tree of the app."
		if measured == 1 {
			verb = " uses "
		}
		p.Use = plural(measured, "app") + verb + sizeText(rss) + " of memory and " + cpuText(cpu) + " of one core." + each
	}
	return p
}

// procState is the state of a local app with its time.
func procState(s inventory.Service, wrong bool, now time.Time) chipView {
	h := s.Host
	at := func(stamp string) (text string) {
		if t, err := time.Parse(time.RFC3339, stamp); err == nil {
			text = " " + inventory.When(t, now)
		}
		return text
	}
	switch {
	case s.State == "starting":
		return chipView{Class: "busy", Glyph: glyphBusy, Label: "Starting…"}
	case s.State == "running" && wrong:
		return chipView{Class: "attention", Glyph: glyphPartial, Label: "Does not answer", Title: fmt.Sprintf("It runs, and nothing answers on port %d", h.Port)}
	case s.State == "running":
		c := chipView{Class: "ok", Glyph: glyphOK, Label: "Running"}
		if t, err := time.Parse(time.RFC3339, h.StartedAt); err == nil {
			c.Label, c.Title = "Running, "+lasts(now.Sub(t)), "Started "+inventory.When(t, now)
		}
		return c
	case h.StoppedByCascade:
		return chipView{Class: "off", Glyph: glyphOff, Label: "Stopped" + at(h.ExitedAt), Title: "Something that it needs stopped, so it stopped too"}
	case h.StoppedByPerson:
		return chipView{Class: "off", Glyph: glyphOff, Label: "Stopped" + at(h.ExitedAt), Title: s.Meta}
	case s.State == "finished":
		return chipView{Class: "off", Glyph: glyphOff, Label: "Done" + at(h.ExitedAt), Title: s.Meta}
	}
	c := chipView{Class: "off", Glyph: glyphOff, Label: "Ended" + at(h.ExitedAt), Title: s.Meta}
	if h.ExitCode != nil {
		c.Label = fmt.Sprintf("Exited %d", *h.ExitCode) + at(h.ExitedAt)
	}
	if wrong {
		c.Class, c.Glyph = "failed", glyphFailed
	}
	return c
}

// lasts is how long something runs, in its largest unit: "26 min".
func lasts(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", max(int(d.Seconds()), 0))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d h", int(d.Hours()))
	}
	return fmt.Sprintf("%d d", int(d.Hours()/24))
}

func sizeText(n int64) string {
	if mb := (n + 1<<19) >> 20; mb < 1024 {
		return fmt.Sprintf("%d MB", mb)
	}
	return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
}

func cpuText(percent float64) string { return fmt.Sprintf("%.1f %%", percent) }

// PID, CPU and Memory are a dash when there is nothing to say.
func (r procRow) PID() string {
	if r.Service.Host.PID == 0 {
		return "\u2014"
	}
	return fmt.Sprint(r.Service.Host.PID)
}

func (r procRow) CPU() string {
	if !r.Service.Host.Measured {
		return "\u2014"
	}
	return cpuText(r.Service.Host.CPUPercent)
}

func (r procRow) Memory() string {
	if !r.Service.Host.Measured {
		return "\u2014"
	}
	return sizeText(r.Service.Host.RSSBytes)
}

// Name is the app for a person who does not see the row around it.
func (r procRow) Name() string { return cmp.Or(r.Service.Label, envName(r.Service)) }

// QuietPort is the port of a server where nothing answers now. Every app gets a port, also
// a command that never opens it.
func (r procRow) QuietPort() string {
	h := r.Service.Host
	if h.Port == 0 || h.Listening || !h.Listened && r.Service.State != "starting" {
		return ""
	}
	return fmt.Sprintf(":%d", h.Port)
}

// Search is what a sort by name goes by.
func (r procRow) Search() string { return strings.ToLower(r.Name() + " " + r.Branch.Name()) }
