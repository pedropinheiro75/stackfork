package dashboard_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/knowledge"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
)

// graphProjects is what /api/project returns for some plans, built with the real PlanGraph.
func graphProjects(t *testing.T) []any {
	t.Helper()
	c, h := []string{knowledge.ModeContainer}, []string{knowledge.ModeHybrid}
	plans := []struct {
		name  string
		steps []knowledge.Step
	}{{"host apps that start together, and a seed", []knowledge.Step{
		{ID: "prepare", Kind: knowledge.KindPrepare, Args: []string{"--reassign-ports"}},
		{ID: "up", Kind: knowledge.KindComposeUp, Modes: c},
		{ID: "up-deps", Kind: knowledge.KindComposeUp, Modes: h, Exclude: []string{"app", "nginx"}},
		{ID: "migrate", Kind: knowledge.KindExec, Modes: c, Once: knowledge.OnceSchema, Service: "app", Cmd: "npm run db:migrate"},
		{ID: "migrate-host", Kind: knowledge.KindExec, Modes: h, Once: knowledge.OnceSchema, On: knowledge.OnHost, Cmd: "npm run db:migrate"},
		{ID: "seed", Kind: knowledge.KindExec, Modes: c, Once: knowledge.OnceData, Service: "app", Cmd: "npm run db:seed"},
		{ID: "seed-host", Kind: knowledge.KindExec, Modes: h, Once: knowledge.OnceData, On: knowledge.OnHost, Cmd: "npm run db:seed"},
		{ID: "api", Kind: knowledge.KindHost, Modes: h, Name: "api", Cmd: "npm run dev -w api", Dir: "apps/api", Port: 4000},
		{ID: "app", Kind: knowledge.KindHost, Modes: h, Name: "app", Cmd: "npm run dev -w web", Dir: "apps/web", Port: 5173},
	}}, {"a step of both modes after they part", []knowledge.Step{
		{ID: "up", Kind: knowledge.KindComposeUp, Modes: c},
		{ID: "deps", Kind: knowledge.KindComposeUp, Modes: h},
		{ID: "common", Kind: knowledge.KindExec, Service: "app", Cmd: "x"},
		{ID: "web", Kind: knowledge.KindHost, Modes: h, Name: "web", Cmd: "npm run dev", Port: 5173},
	}}, {"steps with the names of other cards", []knowledge.Step{
		{ID: "ready", Kind: knowledge.KindComposeUp},
		{ID: "mode", Kind: knowledge.KindExec, Once: knowledge.OnceData, Service: "app", Cmd: "seed"},
		{ID: "start", Kind: knowledge.KindHost, Modes: h, Name: "web", Cmd: "npm run dev", Port: 5173},
	}}, {"one step", []knowledge.Step{{ID: "ready", Kind: knowledge.KindComposeUp}}}}
	var out []any
	for _, p := range plans {
		plan, root := knowledge.Plan{Status: knowledge.PlanRecorded, AppService: "app", Steps: p.steps}, t.TempDir()
		k := &knowledge.Knowledge{Status: knowledge.StatusVerified, Plan: plan}
		if err := verifiedFixture(k).Save(filepath.Join(root, ".stackfork", "knowledge.json")); err != nil {
			t.Fatal(err)
		}
		o := lifecycle.GraphOpts{Root: root, Main: root, K: k, StateBase: t.TempDir(), HasSecrets: true, EntryTarget: "nginx:80/", EntryURL: "http://x.localhost"}
		modes := slices.DeleteFunc([]string{knowledge.ModeContainer, knowledge.ModeHybrid}, func(m string) bool { return !plan.SupportsMode(m) })
		graphs := map[string]any{}
		for _, m := range modes {
			graphs[m] = lifecycle.PlanGraph(plan, m, o)
		}
		out = append(out, map[string]any{"name": p.name, "modes": modes, "workflow": graphs})
	}
	return out
}

// The canvas draws PlanGraph output as designed: each step once, one Ready per
// mode branch, the seed decision per branch, host apps in one parallel group.
func TestWorkflowCanvasDrawsPlanGraph(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	b, _ := json.Marshal(graphProjects(t))
	fixture := filepath.Join(t.TempDir(), "project.json")
	if err := os.WriteFile(fixture, b, 0o600); err != nil {
		t.Fatal(err)
	}
	script, _ := filepath.Abs("testdata/workflow_plangraph.js")
	out, err := exec.Command(node, script, fixture).CombinedOutput()
	if err != nil || !strings.HasSuffix(strings.TrimSpace(string(out)), "ok") {
		t.Fatalf("workflow_plangraph.js: %v\n%s", err, out)
	}
}
