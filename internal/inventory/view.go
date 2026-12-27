package inventory

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/runs"
)

// View is how a branch reads everywhere: one state, the line that explains
// it, what else is wrong and what can be done now. Decide is the only place
// that chooses. The page, its first HTML, the Project and Repos pages, the
// macOS menu and `list` show a View and decide nothing themselves.
type View struct {
	State string `json:"state"`
	Tone  string `json:"tone"`  // ok, busy, attention, failed or off
	Glyph string `json:"glyph"` // the shape of the state: colour is never its only sign
	Label string `json:"label"`
	// Reason is the second line: what is missing, or how far a run got.
	Reason string `json:"reason,omitempty"`
	// Detail is the longer text of a tooltip.
	Detail string `json:"detail,omitempty"`
	// Problem is an operation that failed. It sits beside the state and never
	// replaces it: a branch whose seed failed can still run.
	Problem string `json:"problem,omitempty"`
	// Live branches have services running, or may have. They sort first and
	// open expanded.
	Live bool `json:"live,omitempty"`
	// Blocked says why nothing that needs Docker can work now: Docker is away, or a person
	// agreed to a removal or a reset. Only an open and a look at the run still do.
	Blocked string `json:"blocked,omitempty"`
	// Locked says that Blocked is about a removal or a reset. Then nothing else can change
	// the branch, also what needs no Docker: a local app, auto sleep, another reset.
	Locked bool `json:"-"`
	// Actions are what a person can do, the first one first.
	Actions []Action `json:"actions,omitempty"`
}

// Action is one thing a person can do to a branch.
type Action struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	// URL is the address that a wake or an open visits.
	URL string `json:"url,omitempty"`
	// Service names the one local app that a restart is about.
	Service string `json:"service,omitempty"`
	// Run is the id of the run to show.
	Run int `json:"run,omitempty"`
}

// Action ids. Up, down and restart are the dashboard's action names.
const (
	ActWake    = "wake"
	ActOpen    = "open"
	ActUp      = "up"
	ActDown    = "down"
	ActRestart = "restart"
	ActRun     = "run"   // show the run in progress
	ActClean   = "clean" // forget environments whose checkout is gone
)

// States that only a View has. The rest are the instance states.
const (
	ViewStarting    = "starting"
	ViewChanging    = "changing"    // a sleep, a wake, a removal or a reset is in progress
	ViewUnconfirmed = "unconfirmed" // it ran out of time and nothing confirmed it
	ViewSleeping    = "sleeping"
)

// Facts is what a decision needs beyond the instance itself.
type Facts struct {
	Docker DockerStatus
	Now    time.Time
	// Seen is when Docker last answered about this branch, and SeenRunning
	// whether its services ran then. Only the dashboard remembers.
	Seen        time.Time
	SeenRunning bool
	// IdleProblem is the sleep or wake that the dashboard could not finish.
	IdleProblem string
	// Doing is what the dashboard does to the branch since a person agreed:
	// Removing… or Resetting….
	Doing string
}

// Silent reports that Docker was asked and did not answer. When every branch
// sleeps or is stopped nobody asks it, and that is no failure.
func (d DockerStatus) Silent() bool { return !d.Reachable && !d.Deferred }

const dockerSilent = "Docker does not answer"

// WakeFailed is the IdleProblem of a wake that did not work: another visit is
// no longer the first thing to try.
const WakeFailed = "Wake failed"

// Decide is the one rule for the state of a branch and its actions. The first
// case that matches wins.
func Decide(i Instance, f Facts) View {
	alive := localApps(i.Services)
	live := i.State == StateRunning || i.State == StatePartial
	if i.State == StateUnknown {
		live = len(alive) > 0 || f.SeenRunning || f.Seen.IsZero() && i.WantRunning
	}
	v := View{State: i.State, Problem: problemOf(i, f), Live: live}
	stop, open, restart := Action{ID: ActDown, Label: "Stop"}, openAction(i), Action{ID: ActRestart, Label: "Restart"}
	if !live {
		stop.Label, open = "Stop and disable wake", Action{}
	}

	switch {
	case f.Doing != "" && (i.LastRun == nil || i.LastRun.Outcome != runs.Running): // the record of a run says more
		v.State = ViewChanging
		v.show("busy", "◔", f.Doing, "")

	case i.State == StateMissingCheckout:
		v.show("failed", "⊘", "Checkout missing", "its folder is gone")
		v.act(Action{ID: ActClean, Label: "Clean up"})

	case i.State == StateMissingBranch:
		v.show("failed", "⊘", "Branch missing", "the branch no longer exists")
		v.act(Action{ID: ActClean, Label: "Clean up"})

	case i.LastRun != nil && i.LastRun.Outcome == runs.Running:
		lr := i.LastRun
		v.State = ViewStarting
		v.show("busy", "◔", "Starting…", "")
		v.Detail = "Start in progress"
		if lr.Trigger == "live" {
			v.Detail = "Live run in progress"
		} else if lr.Command == "reset" {
			v.Label, v.Detail = "Resetting…", "Reset in progress"
		}
		if lr.Step != "" {
			v.Reason = fmt.Sprintf("step %d of %d", lr.StepN, lr.StepTotal)
			v.Detail = v.Reason + ": " + lr.Step
		}
		// A second start is refused, and a stop would take the services away
		// from the run.
		v.act(Action{ID: ActRun, Label: "View run", Run: lr.ID}, open)

	case i.State == StateUnknown && i.Root == "":
		v.show("attention", "?", "Unknown", "its record cannot be read")

	case i.State == StateUnknown:
		reason := dockerSilent
		switch {
		case len(alive) > 0:
			reason = NameList(alive) + plural(alive, " still runs", " still run")
		case f.SeenRunning:
			reason = "running " + When(f.Seen, f.Now)
		case !f.Seen.IsZero():
			reason = "stopped " + When(f.Seen, f.Now)
		}
		v.show("attention", "?", "Unknown", reason)
		v.act(open)

	case i.IdlePending && f.Now.Before(i.PendingUntil):
		reason := "sleep or wake in progress" // a record of an older version does not say which
		switch i.PendingTarget {
		case "exited":
			reason = "going to sleep"
		case "running":
			reason = "waking up"
		}
		v.State = ViewChanging
		v.show("busy", "◔", "Changing state", reason)
		// A start is refused until the stop can no longer undo it.
		v.act(wakeAction(i), stop)

	case i.IdlePending:
		v.State = ViewUnconfirmed
		v.show("attention", "◐", "Not confirmed", stillUp(i))
		v.wakeOrStart(i, f, stop)

	case i.State == StatePartial:
		lacks := lacking(i.Services)
		v.show("attention", "◐", "Partial", cmp.Or(lackText(lacks), "its services cannot be read"))
		first := Action{ID: ActUp, Label: "Start"}
		if len(lacks) > 0 && !slices.ContainsFunc(lacks, func(l lack) bool { return !l.restart }) {
			first = Action{ID: ActRestart, Label: "Restart " + lacks[0].name, Service: HostPrefix + lacks[0].name}
		}
		v.act(first, open, stop, restart)

	case i.State == StateRunning:
		v.show("ok", "●", "Running", "")
		var sick []string
		for _, s := range i.Services {
			if s.State == "running" && s.Health == "unhealthy" {
				sick = append(sick, s.Name)
			}
		}
		if len(sick) > 0 {
			v.Reason = NameList(sick) + plural(sick, " is unhealthy", " are unhealthy")
		}
		v.act(open, stop, restart)

	case i.Sleeping:
		v.State = ViewSleeping
		v.show("off", "○", "Sleeping", "")
		if i.WakeURL == "" && !f.Docker.Silent() {
			v.Reason = "URL wake unavailable"
		}
		v.wakeOrStart(i, f, stop)

	default:
		v.State = StateStopped
		v.show("off", "○", "Stopped", "")
		v.act(Action{ID: ActUp, Label: "Start"})
	}
	if f.Doing != "" {
		v.Blocked, v.Locked = f.Doing+" Wait for its end.", true
	}
	if f.Docker.Silent() {
		v.Blocked = dockerSilent
	}
	return v
}

func (v *View) show(tone, glyph, label, reason string) {
	v.Tone, v.Glyph, v.Label, v.Reason = tone, glyph, label, reason
}

// act keeps the actions that exist: an open or a wake without an address is none.
func (v *View) act(actions ...Action) {
	for _, a := range actions {
		if a.ID != "" {
			v.Actions = append(v.Actions, a)
		}
	}
}

// wakeOrStart offers a visit to the wake address before a manual start, unless
// the last visit already failed.
func (v *View) wakeOrStart(i Instance, f Facts, stop Action) {
	wake, start := wakeAction(i), Action{ID: ActUp, Label: "Start manually"}
	if f.IdleProblem == WakeFailed {
		wake, start = start, wake
	}
	v.act(wake, start, stop)
}

func wakeAction(i Instance) Action {
	if !webURL(i.WakeURL) {
		return Action{}
	}
	return Action{ID: ActWake, Label: "Wake", URL: i.WakeURL}
}

// openAction visits the running app. While a sleep or a wake is pending only
// the wake address can finish the recovery, so the app's own port is no way in.
func openAction(i Instance) Action {
	if i.IdlePending {
		return Action{}
	}
	a, err := OpenApp(i.Apps, i.EntryNone, true)
	if err != nil || !webURL(a.URL) {
		return Action{}
	}
	return Action{ID: ActOpen, Label: "Open App", URL: a.URL}
}

func webURL(u string) bool {
	return strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://")
}

// Action is the first action with that id, blocked or not; nil when the
// branch offers none.
func (v View) Action(id string) *Action {
	for i := range v.Actions {
		if v.Actions[i].ID == id {
			return &v.Actions[i]
		}
	}
	return nil
}

// Line is the view in one line of plain text: "partial (db is down)".
func (v View) Line() string {
	s := strings.ToLower(strings.TrimSuffix(v.Label, "…"))
	var more []string
	for _, m := range []string{v.Reason, strings.ToLower(v.Problem)} {
		if m != "" {
			more = append(more, m)
		}
	}
	if len(more) > 0 {
		s += " (" + strings.Join(more, "; ") + ")"
	}
	return s
}

// problemOf is the newest operation that failed and that nothing has fixed.
func problemOf(i Instance, f Facts) string {
	lr := i.LastRun
	switch {
	case i.SeedCommand != "": // set only while a seed failed
		return "Seed failed"
	case f.IdleProblem != "":
		return f.IdleProblem
	case lr != nil && lr.Outcome == runs.Failed:
		return lr.Verb() + " failed"
	case lr != nil && lr.Outcome == runs.Interrupted:
		return lr.Verb() + " interrupted"
	}
	return ""
}

// Verb names a run to a person: Start, Reset for a reset, Env change for an
// env apply, Seed for a seed, or what started it when nobody asked for it.
func (r LastRun) Verb() string {
	switch {
	case r.Trigger == "live":
		return "Live run"
	case r.Trigger == "resume":
		return "Resume"
	case r.Trigger == "cascade":
		return "Cascade stop"
	case r.Trigger == "proxy": // its local apps got a new address
		return "Restart"
	case r.Command == "reset":
		return "Reset"
	case r.Command == "env":
		return "Env change"
	case r.Command == "seed":
		return "Seed"
	}
	return "Start"
}

// lack is one thing that a branch needs and does not have. note ends the
// sentence when it is the only one of its kind. restart is a local app that
// Start leaves as it is: one that is alive, or one that exited cleanly and is
// not in the plan.
type lack struct {
	name, why, note string
	restart         bool
	app             bool // a local app that ended by itself or does not answer
}

const (
	lackDown       = "down"
	lackRestarting = "restarting"
	lackPaused     = "paused"
	lackWaiting    = "waiting"
	lackEnded      = "ended"
	lackSilent     = "silent"
)

// lackWords lists why something is missing, worst first.
var lackWords = []struct{ why, one, many string }{
	{lackDown, " is down", " are down"},
	{lackRestarting, " keeps restarting", " keep restarting"},
	{lackPaused, " is paused", " are paused"},
	{lackWaiting, " waits", " wait for their dependencies"},
	{lackEnded, " ended", " ended"},
	{lackSilent, " does not answer", " do not answer"},
}

// lacking lists what keeps a branch from being complete, worst first: a
// container that the last start selected and that does not run, a local app of
// the plan or a local server that ended by itself, and a local server that
// does not answer. A finished command, an app that a person stopped and a
// service that this mode leaves out are not missing.
func lacking(services []Service) []lack {
	// A container that runs, or that should, does the work of the local app of its name.
	inStack := map[string]bool{}
	for _, s := range services {
		if s.Host == nil {
			inStack[s.Name] = s.State == "running" || !s.LeftOut && s.State != ServiceOptional
		}
	}
	by := map[string][]lack{}
	add := func(l lack) { by[l.why] = append(by[l.why], l) }
	for _, s := range services {
		switch h := s.Host; {
		case h != nil && inStack[s.Label]:
		case h != nil && s.State == "exited" && !h.StoppedByPerson && (s.Planned || h.Listened):
			l := lack{name: s.Label, why: lackEnded, app: !h.StoppedByCascade}
			if h.ExitCode != nil {
				l.note, l.restart = fmt.Sprintf(", exit %d", *h.ExitCode), *h.ExitCode == 0 && !s.Planned
			}
			add(l)
		case h != nil && s.State == "running" && h.Port != 0 && !h.Listening && (s.Serves || h.Listened):
			add(lack{name: s.Label, why: lackSilent, restart: true, app: true})
		case h != nil:
		case s.Finished || s.LeftOut || s.State == "running" || s.State == ServiceOptional || s.State == StateUnknown:
		case s.State == "restarting":
			add(lack{name: s.Name, why: lackRestarting})
		case s.State == "paused":
			add(lack{name: s.Name, why: lackPaused})
		case s.State == StateWaiting:
			add(lack{name: s.Name, why: lackWaiting, note: " for " + NameList(s.WaitingFor)})
		default:
			add(lack{name: s.Name, why: lackDown})
		}
	}
	var out []lack
	for _, w := range lackWords {
		out = append(out, by[w.why]...)
	}
	return out
}

// AppProblems are the local apps that keep a branch from being complete, by name: a
// server that ended by itself or does not answer (see lacking). One that stopped with
// something that it needs is no problem of its own.
func AppProblems(services []Service) map[string]bool {
	out := map[string]bool{}
	for _, l := range lacking(services) {
		if l.app {
			out[l.name] = true
		}
	}
	return out
}

// RestartTargets are what a restart of the whole branch acts on: every
// container that runs or should, and the local servers that run. A finished
// job, a local command and a service that the last start left out stay as they
// are. A service without a container has nothing to restart.
func (i Instance) RestartTargets() (services, apps []string) {
	for _, s := range i.Services {
		switch h := s.Host; {
		case h != nil:
			if (s.State == "running" || s.State == "starting") && (s.Planned || h.Listened) {
				apps = append(apps, s.Label)
			}
		case s.State == "running",
			!s.Finished && !s.LeftOut && s.State != StateStopped && s.State != ServiceOptional && s.State != StateUnknown:
			services = append(services, s.Name)
		}
	}
	return services, apps
}

// lackText names what is missing in at most two parts: "db is down, web does
// not answer".
func lackText(lacks []lack) string {
	var parts []string
	for _, w := range lackWords {
		var names []string
		note := ""
		for _, l := range lacks {
			if l.why == w.why {
				names, note = append(names, l.name), l.note
			}
		}
		switch {
		case len(names) == 1:
			parts = append(parts, names[0]+w.one+note)
		case len(names) > 1:
			parts = append(parts, NameList(names)+w.many)
		}
	}
	return strings.Join(parts[:min(len(parts), 2)], ", ")
}

// stillUp says which containers run after a sleep or a wake that nothing confirmed.
func stillUp(i Instance) string {
	var up []string
	all := true
	for _, s := range i.Services {
		if s.Host != nil {
			continue
		}
		if s.State == "running" {
			up = append(up, s.Name)
		} else if s.State != ServiceOptional && !s.Finished && !s.LeftOut {
			all = false
		}
	}
	switch {
	case len(up) == 0:
		return "no service runs"
	case all:
		return "every service runs"
	case i.PendingTarget == "exited":
		return NameList(up) + plural(up, " still runs", " still run")
	}
	return "only " + NameList(up) + plural(up, " runs", " run")
}

// localApps are the names of the local apps that run.
func localApps(services []Service) []string {
	var out []string
	for _, s := range services {
		if s.Host != nil && (s.State == "running" || s.State == "starting") {
			out = append(out, s.Label)
		}
	}
	return out
}

// When is "at 14:30", with the day when it is not today.
func When(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return "at " + t.Format("15:04")
	}
	return "on " + t.Format("Jan 2 at 15:04")
}

// NameList is "db", "db and cache" or "db, cache and 2 more".
func NameList(names []string) string {
	switch n := len(names); n {
	case 0:
		return ""
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	default:
		return fmt.Sprintf("%s, %s and %d more", names[0], names[1], n-2)
	}
}

func plural(names []string, one, many string) string {
	if len(names) == 1 {
		return one
	}
	return many
}
