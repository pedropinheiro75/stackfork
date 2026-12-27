package dashboard_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runAppJS loads static/app.js in Node (a stub document) and runs one case
// file from testdata; the case asserts on the functions app.js exports.
func runAppJS(t *testing.T, caseFile string) {
	t.Helper()
	runScript(t, "app.js", caseFile)
}

func runScript(t *testing.T, script, caseFile string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	abs := func(p string) string { a, _ := filepath.Abs(p); return a }
	out, err := exec.Command(node, abs("testdata/appjs_harness.js"), abs(filepath.Join("static", script)), abs(filepath.Join("testdata", caseFile))).CombinedOutput()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), "ok") {
		t.Fatalf("%s: %v\n%s", caseFile, err, out)
	}
}

// The assertions of all these cases mind what loose ones do not.
func TestPageAssertionsAreStrict(t *testing.T) {
	runAppJS(t, "harness.case.js")
}

// The page of a branch: its addresses, an answer that is late, a branch that is
// gone, and the log of a step across renders.
func TestBranchPageScript(t *testing.T) {
	runScript(t, "branch.js", "branch.case.js")
}

// The logs of a branch: the lines to look at, their order, a reader in the middle, a
// stream that ends, and logs that stay hidden.
func TestLogsScript(t *testing.T) {
	runScript(t, "logs.js", "logs.case.js")
}

// The views and their addresses, with the pages that have a script of their own.
func TestViewsFollowTheAddress(t *testing.T) {
	runAppJS(t, "views.case.js")
}

// Environments on the page: what a filter and a search leave, the order, a poll
// that changes something under a person, and an action on its way.
func TestTreeOnThePage(t *testing.T) {
	runAppJS(t, "tree.case.js")
}

// A finished Start removes only its own progress text, and the Retry of a branch
// stays disabled while its Start is in flight.
func TestStartsKeepOwnProgressAndDisabledRetry(t *testing.T) {
	runAppJS(t, "starts.case.js")
}

// The secrets: a check or a dialog on its way over a poll (design D14), the dialog that adds
// one with its two steps, and the question before Unmap.
func TestSecretsScript(t *testing.T) {
	runScript(t, "secrets.js", "secrets.case.js")
}

// A reset streams, shows its progress and fails like a Start, but is not one.
func TestResetStreamsLikeStart(t *testing.T) {
	runAppJS(t, "reset.case.js")
}

// Live mode on the page: a failed live run toasts once and a succeeded one
// not at all; the switch and the cleanup buttons post one call each (add-live-mode D14).
func TestLiveModeOnThePage(t *testing.T) {
	runAppJS(t, "live_ui.case.js")
}

// The question before a reset, a removal or a stop (ask.go): when it opens, what it waits
// for, and what a person hears when nothing happened.
func TestAskScript(t *testing.T) {
	runScript(t, "ask.js", "ask.case.js")
}

// Start a branch (start.go): what the search and the other choices mean, what the click
// sends, and a start that fails before it begins.
func TestStartScript(t *testing.T) {
	runScript(t, "start.js", "start.case.js")
}

// Set up with your agent (setup.go): the dialog, the window that it opens, and one that does
// not open.
func TestSetupScript(t *testing.T) {
	runScript(t, "setup.js", "setup.case.js")
}

// Search or run a command (palette.go): the keys, the last word for the last text, and what a
// choice does.
func TestPaletteScript(t *testing.T) {
	runScript(t, "palette.js", "palette.case.js")
}

// Processes: what a person chose stays while the server writes the rows again.
func TestProcessesScript(t *testing.T) {
	runScript(t, "processes.js", "processes.case.js")
}

// Settings: a change is saved at once, a refusal is in its row, and what a person types stays.
func TestSettingsScript(t *testing.T) {
	runScript(t, "settings.js", "settings.case.js")
}

// Disk: the newest answer stays, and the page asks again while Docker measures.
func TestDiskScript(t *testing.T) {
	runScript(t, "disk.js", "disk.case.js")
}

// The variables of a branch: drafts against what the server sends, what Save sends, and
// a person who types while answers come (add-env-overrides D7).
func TestVariablesScript(t *testing.T) {
	runScript(t, "variables.js", "variables.case.js")
}

// The page of a repository: its addresses, what a visit asks for, a repository that is gone,
// and what each tab does with a choice.
func TestRepositoryScript(t *testing.T) {
	runScript(t, "repository.js", "repository.case.js")
}

// The list of repositories: what a person chose stays while the server writes the rows again,
// and Rescan ends when the scan does.
func TestRepositoriesScript(t *testing.T) {
	runScript(t, "repositories.js", "repositories.case.js")
}
