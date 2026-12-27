package dashboard

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPlanRunAllowlist(t *testing.T) {
	old := worktreeClean
	defer func() { worktreeClean = old }()
	worktreeClean = func(string) bool { return true }
	s := &Server{}
	wt := func(repo, path string) (bool, string) { return repo == "/r" && path == "/r/.worktrees/a", "sf-a-1" }
	refused := []string{
		"stackfork prune --stopped", // Disk has a question of its own (askPrune)
		"rm -rf /", "stackfork config add-root /", "stackfork up; rm -rf /", "stackfork up && echo x",
		"stackfork prepare -f x.yaml", "stackfork --state-dir /tmp up", "stackfork learn record recipe --seed-once x",
		"git -C /r worktree remove --force /r/.worktrees/a", "git -C /r worktree remove /r", "git push",
		"docker rm postgres", "docker volume rm x", "stackfork proxy down", "stackfork up $(id)",
		"stackfork restart db", "stackfork up", "stackfork down --volumes", // for which environment?
	}
	for _, c := range refused {
		if p, err := s.planRun(c, "", wt); err == nil {
			t.Errorf("%q allowed: %+v", c, p)
		}
	}
	cases := []struct {
		cmd, root, args string
		confirm         bool
	}{
		{"stackfork --instance sf-a-1 seed", "", "--instance sf-a-1 seed", false},
		{"stackfork up", "/w", "--root /w up", false},
		{"stackfork restart db", "/w", "--root /w restart db", false},
		{"stackfork prepare --reassign-ports", "/w", "--root /w prepare --reassign-ports", false},
		{"stackfork --instance sf-a-1 seed --force", "", "--instance sf-a-1 seed --force", true},
		{"stackfork down --instance sf-a-1 --volumes", "/w", "down --instance sf-a-1 --volumes", true},
		{"stackfork down --instance sf-a-1 --volumes --forget", "/w", "down --instance sf-a-1 --volumes --forget", true},
		{"stackfork gc", "/w", "gc --apply", true},
		{"git -C '/r' worktree remove '/r/.worktrees/a'", "", "-C /r worktree remove /r/.worktrees/a", true},
		{"docker rm sf-a-1-app-run-1", "", "rm sf-a-1-app-run-1", false},
	}
	for _, c := range cases {
		p, err := s.planRun(c.cmd, c.root, wt)
		if err != nil {
			t.Errorf("%q refused: %v", c.cmd, err)
			continue
		}
		if got := strings.Join(p.Args, " "); got != c.args || (p.Confirm != "") != c.confirm {
			t.Errorf("%q: args %q confirm %q", c.cmd, got, p.Confirm)
		}
	}
}

// A destructive command the person cancels in the dialog never runs.
func TestRunCancelledInDialogRunsNothing(t *testing.T) {
	old := Confirm
	defer func() { Confirm = old }()
	asked := ""
	Confirm = func(title, text string) (bool, error) { asked = text; return false, nil }
	srv, err := New(t.TempDir(), t.TempDir(), "test", 55127)
	if err != nil {
		t.Fatal(err)
	}
	req := strings.NewReader(`{"command":"stackfork --instance sf-x-0123456789ab seed --force"}`)
	rec := doRun(srv, req)
	if !strings.Contains(rec, "cancelled; nothing ran") || !strings.Contains(asked, "seed --force") {
		t.Fatalf("response %s, dialog %q", rec, asked)
	}
}

// After a command that can take something away the sizes in Disk are old, and after a no they
// are not.
func TestDiskIsOldAfterACommand(t *testing.T) {
	defer func(old func(string, string) (bool, error)) { Confirm = old }(Confirm)
	srv, err := New(t.TempDir(), t.TempDir(), "test", 55127)
	if err != nil {
		t.Fatal(err)
	}
	for _, yes := range []bool{false, true} {
		Confirm = func(string, string) (bool, error) { return yes, nil }
		srv.disk.count.at, srv.disk.frees = time.Now(), 0
		doRun(srv, strings.NewReader(`{"command":"stackfork gc"}`)) // the test itself is no stackfork, so nothing goes
		if old := srv.disk.count.at.IsZero() && srv.disk.frees == 1; old != yes {
			t.Errorf("a person said %v: %v", yes, old)
		}
	}
}

func doRun(srv *Server, body *strings.Reader) string {
	r := httptest.NewRequest("POST", "/api/run", body)
	r.Host = "127.0.0.1:55127"
	r.Header.Set("X-Stackfork-Token", srv.Token)
	r.Header.Set("Origin", "http://127.0.0.1:55127")
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, r)
	return w.Body.String()
}

func TestPlanRunRefusesDirtyWorktreeBeforeAsking(t *testing.T) {
	old := worktreeClean
	defer func() { worktreeClean = old }()
	worktreeClean = func(string) bool { return false }
	wt := func(repo, path string) (bool, string) { return true, "" }
	if _, err := (&Server{}).planRun("git -C /r worktree remove /r/.worktrees/a", "", wt); err == nil || !strings.Contains(err.Error(), "uncommitted") {
		t.Fatalf("got %v", err)
	}
}

func TestRunChildrenCarryTheDashboardTrigger(t *testing.T) {
	if env := childEnv("stackfork"); !slices.Contains(env, "STACKFORK_TRIGGER=dashboard") {
		t.Fatalf("stackfork child env lacks the trigger")
	}
	if childEnv("git") != nil || childEnv("docker") != nil {
		t.Fatal("only stackfork children get the trigger")
	}
}

// The confirmation for "Remove instance and data" says the instance leaves the list.
func TestPlanRunForgetConfirmationSaysInstanceDisappears(t *testing.T) {
	p, err := (&Server{}).planRun("stackfork down --instance sf-a-1 --volumes --forget", "/w", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"volumes", "disappears from the list", "Start prepares it again"} {
		if !strings.Contains(p.Confirm, w) {
			t.Errorf("confirmation lacks %q: %q", w, p.Confirm)
		}
	}
}
