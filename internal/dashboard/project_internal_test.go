package dashboard

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/inventory"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

func TestTailLinesCapsLinesAndBytes(t *testing.T) {
	if got := tailLines("a\nb\nc\n", 2); got != "b\nc" {
		t.Errorf("lines: %q", got)
	}
	long := strings.Repeat("x", 500)
	var b strings.Builder
	for i := 0; i < 100; i++ {
		b.WriteString(long + "\n")
	}
	got := tailLines(b.String(), 30)
	if len(got) > logTailBytes || !strings.HasSuffix(got, long) || strings.HasPrefix(got, "\n") {
		t.Errorf("len %d, must fit %d and end on the last line", len(got), logTailBytes)
	}
	one := tailLines(strings.Repeat("y", 3*logTailBytes), 30) // one huge line
	if len(one) != logTailBytes {
		t.Errorf("single line len %d", len(one))
	}
}

// The entry of the drawing opens what Open App opens. With services missing only the gateway
// can bring them back, and a branch that sleeps has nothing to open.
func TestOpenURL(t *testing.T) {
	const wake, direct = "http://branch.localhost", "http://127.0.0.1:21001"
	for name, c := range map[string]struct {
		in   inventory.Instance
		want string
	}{
		"nobody confirmed it":         {partialApp(true, ""), ""},
		"nobody did, and it wakes":    {partialApp(true, wake), wake},
		"partial":                     {partialApp(false, ""), direct},
		"it sleeps":                   {inventory.Instance{State: inventory.StateStopped, Sleeping: true, WakeURL: wake}, ""},
		"it never had an environment": {inventory.Instance{State: inventory.StateStopped}, ""},
	} {
		if got := openURL(decided(c.in).View); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// The drawing ends at the entry, with the address that the main checkout has now.
func TestProjectEndsAtTheEntry(t *testing.T) {
	dir := t.TempDir()
	k := &knowledge.Knowledge{Schema: knowledge.CurrentSchema, Status: knowledge.StatusDraft, Entry: &knowledge.Entry{Service: "app", Port: 3000},
		Plan: knowledge.Plan{Status: knowledge.PlanRecorded, Steps: []knowledge.Step{{ID: "up", Kind: knowledge.KindComposeUp}}}}
	if err := k.Save(filepath.Join(dir, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	at := func(url string) *inventory.InstanceRef {
		return &inventory.InstanceRef{Project: "p", View: inventory.View{Actions: []inventory.Action{{ID: inventory.ActOpen, URL: url}}}}
	}
	repo := repos.Repo{Path: dir, Worktrees: []repos.Worktree{{Path: dir, Branch: "main", Main: true, Instance: at("http://main")}, {Path: dir + "/x", Branch: "x", Instance: at("http://x")}}}
	g := emptyServer(t).projectFor(repo, &config.Config{}, "", false).Workflow[knowledge.ModeContainer].(lifecycle.Graph)
	if end := g.Nodes[len(g.Nodes)-1]; end.Kind != "terminal" || end.Label != "app:3000" || end.EntryURL != "http://main" {
		t.Errorf("%+v", end)
	}
	if g := emptyServer(t).projectFor(repos.Repo{Path: t.TempDir()}, &config.Config{}, "", false).Workflow[knowledge.ModeContainer].(lifecycle.Graph); len(g.Nodes) > 0 && g.Nodes[len(g.Nodes)-1].EntryURL != "" {
		t.Errorf("nobody knows how it starts: %+v", g.Nodes)
	}
}
