package lifecycle

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/state"
)

func TestIdleSelection(t *testing.T) {
	dir := t.TempDir()
	model := `{"services":{"web":{"depends_on":{"db":{"required":true}}},"db":{},"worker":{},"debug":{"profiles":["dev"]},"setup":{"profiles":["seed"]},"seed":{"profiles":["seed"],"depends_on":{"setup":{"condition":"service_completed_successfully"}}}}}`
	if err := os.WriteFile(filepath.Join(dir, "compose.json"), []byte(model), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "manifest.json")
	if err := state.WritePrivate(path, state.Manifest{}); err != nil {
		t.Fatal(err)
	}
	check := func(opts Options, yes, no []string) {
		t.Helper()
		if err := recordWant("up", dir, "", "", opts); err != nil {
			t.Fatal(err)
		}
		m, err := state.ReadManifest(path)
		if err != nil || !m.WantRunning {
			t.Fatal(m, err)
		}
		actual := func(names []string) map[string]string {
			ids := map[string]string{}
			for _, name := range names {
				ids[name] = name
			}
			return ids
		}
		if yes != nil && !idleSelection(dir, m, actual(yes)) {
			t.Fatal("refused", yes)
		}
		if idleSelection(dir, m, actual(no)) {
			t.Fatal("accepted", no)
		}
	}
	defaultSet := []string{"web", "db", "worker"}
	check(Options{}, defaultSet, []string{"web", "worker"})
	check(Options{Profiles: []string{"dev"}}, append(defaultSet, "debug"), defaultSet)
	whole := func(names ...string) *Selection { return &Selection{Services: names} }
	check(Options{Whole: whole("web"), Services: []string{"web"}}, []string{"web", "db"}, []string{"web"})
	check(Options{Services: []string{"worker"}}, []string{"web", "db"}, []string{"worker"})
	check(Options{Whole: whole("web", "worker"), Services: []string{"web"}}, defaultSet, []string{"web", "db"}) // one up of several
	check(Options{Whole: whole(), Services: []string{"db"}}, defaultSet, []string{"db"})
	check(Options{Whole: whole("seed"), Services: []string{"seed"}}, nil, []string{"setup", "seed"})
	check(Options{}, defaultSet, []string{"web", "db"})
}

func TestIdleLegacyReservationNeedsConfirmation(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "idle.json"), []byte(`{"minutes":5,"containers":["id"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := state.ReadIdle(dir)
	if err != nil || !p.Reserved() || !p.Pending || p.Sleeping() {
		t.Fatal(p, err)
	}
	if release, err := HoldVolumeCopy(dir); err == nil {
		release()
		t.Fatal("allowed work during recovery")
	}
}

func TestIdleSetupSelection(t *testing.T) {
	completed := map[string]any{"condition": "service_completed_successfully", "required": false}
	services := map[string]any{
		"web":    map[string]any{"depends_on": map[string]any{"setup": completed}},
		"setup":  map[string]any{"profiles": []any{"seed"}},
		"worker": map[string]any{"profiles": []any{"jobs"}, "depends_on": []any{"setup"}},
		"api":    map[string]any{"profiles": []any{"dev"}, "depends_on": []any{"web"}},
	}
	model := map[string]any{"services": services}
	check := func(m state.Manifest, allowed bool) {
		t.Helper()
		err := checkIdleServices(model, &m, nil)
		if (err == nil) != allowed || err != nil && !strings.Contains(err.Error(), "service_completed_successfully") {
			t.Fatal("unexpected setup policy", m.UpServices, m.UpProfiles, err)
		}
	}
	check(state.Manifest{}, true)
	check(state.Manifest{UpProfiles: []string{"dev"}}, true)
	check(state.Manifest{UpProfiles: []string{"seed"}}, false)
	check(state.Manifest{UpProfiles: []string{"*"}}, false)
	check(state.Manifest{UpServices: []string{"web", "setup"}}, false)
	check(state.Manifest{UpServices: []string{"web", "worker"}}, false)
	check(state.Manifest{UpServices: []string{"worker"}}, true)
	// Compose also enables the profiles of explicitly named targets.
	web := services["web"].(map[string]any)
	web["profiles"] = []any{"seed"}
	check(state.Manifest{UpServices: []string{"web"}}, false)
	web["profiles"] = []any{"seed", "dev"}
	// With dev already enabled, naming web does not activate seed.
	check(state.Manifest{UpServices: []string{"web"}, UpProfiles: []string{"dev"}}, true)
	web["profiles"] = []any{"dev"}
	check(state.Manifest{UpServices: []string{"web"}}, true)
	delete(web, "profiles")
	if checkIdleServices(model, &state.Manifest{}, map[string]string{"web": "1", "setup": "2"}) == nil {
		t.Fatal("ignored a present optional setup job")
	}
	completed["required"] = true
	check(state.Manifest{UpServices: []string{"api"}}, false)
	check(state.Manifest{UpServices: []string{"worker"}}, true)
	services["web"].(map[string]any)["profiles"] = []any{"dev"}
	services["other"] = map[string]any{}
	check(state.Manifest{}, true) // the entire dependency chain is inactive
}
