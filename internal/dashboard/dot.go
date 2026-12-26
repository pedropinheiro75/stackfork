package dashboard

import (
	"fmt"
	"html/template"
	"regexp"
	"strings"

	"github.com/pedropinheiro75/stackfork/internal/inventory"
)

// chipView is one StatusChip: a state tone, a glyph and a word (never colour
// alone). project.js's viewChip must produce the same values.
type chipView struct{ Class, Glyph, Label, Title string }

const (
	glyphOK        = "●" // ●
	glyphPartial   = "◐" // ◐
	glyphAttention = "▲" // ▲
	glyphFailed    = "⊘" // ⊘
	glyphBusy      = "◔" // ◔
	glyphOff       = "○" // ○
)

// serviceChip is a service's chip: health decides a running service's tone.
func serviceChip(s inventory.Service) chipView {
	c := chipView{Class: "off", Glyph: glyphOff, Title: dotTitle(s)}
	switch {
	case s.State == "running" && s.Health == "unhealthy":
		c.Class, c.Glyph, c.Label = "attention", glyphAttention, "Unhealthy"
	case s.State == "running" && s.Health == "health: starting":
		c.Class, c.Glyph, c.Label = "busy", glyphBusy, "Starting…"
	case s.State == "running" && s.Host != nil && s.Host.Port != 0 && !s.Host.Listening:
		c.Class, c.Glyph, c.Label = "attention", glyphAttention, fmt.Sprintf("Running · not answering on :%d", s.Host.Port)
	case s.State == "running":
		c.Class, c.Glyph, c.Label = "ok", glyphOK, "Running"
	case s.State == "finished":
		c.Label = "Finished · " + s.Meta
	case s.State == "starting":
		c.Class, c.Glyph, c.Label = "busy", glyphBusy, "Starting…"
	case s.State == "dead":
		c.Class, c.Glyph, c.Label = "failed", glyphFailed, "Dead"
	case s.State == "restarting":
		c.Class, c.Glyph, c.Label = "attention", glyphAttention, "Restarting"
	case s.State == inventory.StateWaiting:
		c.Class, c.Glyph, c.Label = "busy", glyphBusy, "Waiting"
	case s.State == inventory.StateNotStarted:
		c.Label = "Not started"
	case s.State == inventory.ServiceOptional:
		c.Label = "Optional"
	case s.State == "exited" || s.State == "stopped":
		c.Label = "Stopped"
	case s.State == inventory.StateUnknown || s.State == "":
		c.Glyph, c.Label = "?", "Unknown"
	default:
		c.Label = strings.ToUpper(s.State[:1]) + s.State[1:]
	}
	return c
}

func dotTitle(s inventory.Service) string {
	switch {
	case s.State == inventory.ServiceOptional:
		return "not started (optional)"
	case s.State == inventory.StateNotStarted:
		return "not started"
	case s.State == inventory.StateWaiting:
		return "waiting for " + strings.Join(s.WaitingFor, ", ") + " to become healthy"
	case s.State == "running" && s.Health == "unhealthy":
		return "running, unhealthy"
	case s.State == "running" && s.Health == "health: starting":
		return "running, health check starting"
	case s.State == inventory.StateUnknown:
		return "Docker does not answer"
	}
	return s.State
}

// icon is one symbol of the icon sheet (templates/icons.html.tmpl). It is
// decoration: the control around it carries the name. app.js's icon must match.
func icon(name string) template.HTML {
	return template.HTML(`<svg class="i" aria-hidden="true" focusable="false"><use href="#i-` + template.HTMLEscapeString(name) + `"/></svg>`)
}

// glyph is the shape of a state, next to its word: colour is never its only sign.
func glyph(c chipView) template.HTML {
	return template.HTML(`<svg class="g g-` + template.HTMLEscapeString(c.Class) + `" aria-hidden="true" focusable="false"><use href="#g-` + glyphName(c) + `"/></svg>`)
}

// withCode shows the `commands` of a sentence as code.
func withCode(text string) template.HTML {
	var b strings.Builder
	for i, part := range strings.Split(text, "`") {
		if i%2 == 0 {
			b.WriteString(template.HTMLEscapeString(part))
		} else {
			b.WriteString("<code>" + template.HTMLEscapeString(part) + "</code>")
		}
	}
	return template.HTML(b.String())
}

var hashSuffix = regexp.MustCompile(`-[0-9a-f]{12}$`)

// displayName is the project slug without its instance prefix and trailing
// hash: "sf-acme-web-2ffa6841c75d" reads "acme-web". app.js's displayName
// must match.
func displayName(project string) string {
	if n := hashSuffix.ReplaceAllString(projectSlug(project), ""); n != "" {
		return n
	}
	return project
}

// plural is "1 leftover one-off container" / "2 leftover one-off containers".
func plural(n int, one string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// runnable says that the page offers to run a command. A placeholder keeps it
// copy-only, and the server checks its allowlist again (planRun).
var (
	runnableCmd = regexp.MustCompile(`^(stackfork|git|docker) `)
	placeholder = regexp.MustCompile(`[<>\x{2026}]|\b[A-Z]{3,}\b`)
)

func runnable(cmd string) bool { return runnableCmd.MatchString(cmd) && !placeholder.MatchString(cmd) }

// warningCommands are the commands the warnings name, minus the down
// command the menu already lists (cliCommands' tail).
func warningCommands(cmds []string) []string {
	if len(cmds) > 1 {
		return cmds[1:]
	}
	return nil
}

// endpointTitle is the whole address, with the reason why it does not answer.
func endpointTitle(e inventory.Endpoint, state string) string {
	switch state {
	case "running":
		return e.URL
	case inventory.StateUnknown:
		return e.URL + " (unknown)"
	case inventory.ServiceOptional, inventory.StateNotStarted, inventory.StateWaiting:
		return e.URL + " (not started)"
	}
	return e.URL + " (stopped)"
}
