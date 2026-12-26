package dashboard

import (
	"fmt"
	"strings"
)

// What the row of a branch shows of its last run (design.md D14).

// runView is the notice of a failed or interrupted run.
type runView struct {
	Tone        string // failed or attention
	Title       string
	Step, Tail  string
	Run         int
	Retry       string // a command /api/run runs; empty when Retry starts the checkout again
	RetryStart  bool   // Retry sends the Repos Start action for Checkout
	CanRetry    bool
	RetryAction string // RetryStart: the Repos action (start or reset) and the button's title
	RetryTitle  string
	Repo        string // main checkout of the repo, for the Start action
	RetryLive   bool   // a failed live run: the button is Resume, and resumes live mode
	FromMain    bool   // RetryStart with reset: the Retry sends from_main
}

type lastRunMenu struct {
	Run   int
	Label string // Last start, Last live run
	Text  string // 41 s, 5 min ago
}

// isStartEnvRetry tells a retry that repeats the whole Start from one that
// repeats a single command (seed, up).
func isStartEnvRetry(cmd string) bool {
	return strings.HasPrefix(cmd, "stackfork --root ") && strings.HasSuffix(cmd, " start-env")
}

// isResetRetry is the retry a failed reset records.
func isResetRetry(cmd string) bool {
	return strings.HasPrefix(cmd, "stackfork --root ") && (strings.HasSuffix(cmd, " reset --yes") || isResetFromMainRetry(cmd))
}

// isResetFromMainRetry is the retry a failed reset --from-main records.
func isResetFromMainRetry(cmd string) bool {
	return strings.HasPrefix(cmd, "stackfork --root ") && strings.HasSuffix(cmd, " reset --yes --from-main")
}

// seedCovers is true when the seed notice already reports the failure of the
// last run, so the row never shows two notices for one failure.
func (c branchRow) seedCovers() bool {
	lr := c.LastRun
	return lr != nil && lr.Outcome == "failed" && c.SeedCommand != "" && lr.FailedStep != "" && c.SeedRun == lr.ID && c.SeedStep == lr.FailedStep
}

// RunCallout is nil unless the last run failed or was interrupted.
func (c branchRow) RunCallout() *runView {
	lr := c.LastRun
	if lr == nil || (lr.Outcome != "failed" && lr.Outcome != "interrupted") || c.seedCovers() {
		return nil
	}
	v := &runView{Tone: "failed", Title: lr.Verb() + " failed", Step: lr.FailedStep, Tail: lr.Tail, Run: lr.ID}
	if lr.Outcome == "interrupted" {
		v.Tone, v.Title = "attention", lr.Verb()+" interrupted"
	}
	if lr.FailedStep != "" {
		v.Title += " at step"
	}
	switch {
	case lr.Trigger == "live":
		v.CanRetry, v.RetryLive, v.Repo = true, true, mainOf(c.Instance)
	case lr.Retry == "":
	case isStartEnvRetry(lr.Retry):
		v.CanRetry, v.RetryStart, v.Repo = true, true, mainOf(c.Instance)
		v.RetryAction, v.RetryTitle = "start", "Start again"
	case isResetRetry(lr.Retry):
		v.CanRetry, v.RetryStart, v.Repo = true, true, mainOf(c.Instance)
		v.RetryAction, v.RetryTitle = "reset", "Reset again"
		v.FromMain = isResetFromMainRetry(lr.Retry)
	default:
		v.CanRetry, v.Retry = true, lr.Retry
	}
	return v
}

// LastRunMenu is the Last start item of the menu, for a run that succeeded.
func (c branchRow) LastRunMenu() *lastRunMenu {
	lr := c.LastRun
	if lr == nil || lr.Outcome != "succeeded" {
		return nil
	}
	return &lastRunMenu{Run: lr.ID, Label: "Last " + strings.ToLower(lr.Verb()),
		Text: durText(lr.EndedAt.Sub(lr.StartedAt).Milliseconds()) + ", " + ago(lr.StartedAt)}
}

// durText must match app.js fmtDur: 320 ms, 41 s, 1 m 5 s.
func durText(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%d ms", ms)
	}
	s := (ms + 500) / 1000
	if s < 60 {
		return fmt.Sprintf("%d s", s)
	}
	return fmt.Sprintf("%d m %d s", s/60, s%60)
}
