//go:build enginevm

package apple

import (
	"os"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/compose"
	"github.com/pedropinheiro75/stackfork/internal/engine/composeplan"
	"github.com/pedropinheiro75/stackfork/internal/engine/guest"
	"github.com/pedropinheiro75/stackfork/internal/identity"
)

// This is the only Compose input to the test. No checkout or model is
// copied into the guest. The fixture keeps its fixed guest project ID.
func plannedAPI(t *testing.T) composeplan.Plan {
	t.Helper()
	data, err := os.ReadFile("../composeplan/testdata/rendered.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := compose.DecodeJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	const branch = "sample"
	project, err := identity.ProjectName(root, branch)
	if err != nil {
		t.Fatal(err)
	}
	isolated, err := compose.Isolate(raw, root, project, "")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := composeplan.FromIsolated(isolated, root, branch, fixtureBudget())
	if err != nil {
		t.Fatal(err)
	}
	_, err = selectAPI(plan)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestComposeApplication(t *testing.T) {
	api := plannedAPI(t).Services[0]
	for name, edit := range map[string]func(*composeplan.Service){
		"service":    func(s *composeplan.Service) { s.Name = "db" },
		"repository": func(s *composeplan.Service) { s.Image = "other.invalid/api@" + guest.ApplicationPin },
		"image": func(s *composeplan.Service) {
			s.Image = "local.invalid/api@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		},
		"target": func(s *composeplan.Service) { s.Target++ },
		"cpu":    func(s *composeplan.Service) { s.Budget.CPU-- },
		"memory": func(s *composeplan.Service) { s.Budget.Memory -= 1 << 20 },
		"tasks":  func(s *composeplan.Service) { s.Budget.Tasks-- },
	} {
		t.Run(name, func(t *testing.T) {
			changed := api
			edit(&changed)
			if s, err := selectAPI(composeplan.Plan{Services: []composeplan.Service{changed}}); err == nil || s != (composeplan.Service{}) {
				t.Fatal("admitted incompatible service")
			}
		})
	}
	for _, services := range [][]composeplan.Service{nil, {api, api}} {
		if _, err := selectAPI(composeplan.Plan{Services: services}); err == nil {
			t.Fatal("expected one service")
		}
	}
}
