package lifecycle

import (
	"os"
	"path/filepath"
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
	check(Options{WholeStack: true, Services: []string{"web"}}, []string{"web", "db"}, []string{"web"})
	check(Options{Services: []string{"worker"}}, []string{"web", "db"}, []string{"worker"})
	check(Options{WholeStack: true, Services: []string{"seed"}}, nil, []string{"setup", "seed"})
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
	if release, err := HoldCloneSource(dir); err == nil {
		release()
		t.Fatal("allowed work during recovery")
	}
}
