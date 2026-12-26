package dashboard_test

import (
	"strings"
	"testing"
)

// The Repos list links each repository name to its page and the expanded row has Open project.
func TestProjectRepoNameLinksToThePage(t *testing.T) {
	e := newBrowserEnv(t)
	e.readyRepo("ready")
	body := e.get("/fragments/repos").Body.String()
	for _, want := range []string{`<a class="repo-name" href="#project/ready?path=`, `class="btn btn-ghost repo-open-project" href="#project/ready?path=`, `aria-label="Worktrees of ready"`} {
		if !strings.Contains(body, want) {
			t.Errorf("repos fragment is missing %s", want)
		}
	}
}
