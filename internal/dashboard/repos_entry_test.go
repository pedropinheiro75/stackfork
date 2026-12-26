package dashboard_test

import (
	"path/filepath"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/knowledge"
)

// The entry of a repository in each state: somebody recorded it, the scan guessed it, nobody
// knows it, or there is none.
func TestRepositoryEntry(t *testing.T) {
	cmd := `data-copy="stackfork learn record entry --service web --port 3000"`
	placeholders := `data-copy="stackfork learn record entry --service S --port N"`
	const recorded, guessed, none = ">Recorded</span>", ">Guessed</span>", "This repository has no web entry."
	web := []knowledge.Service{{Name: "web", Ports: []string{"3000:3000"}}}
	for _, c := range []struct {
		name      string
		entry     *knowledge.Entry
		facts     []knowledge.Service
		want, not []string
	}{
		{"recorded", &knowledge.Entry{Service: "nginx", Port: 80, Path: "/app"}, nil, []string{`<code class="mono">nginx:80/app</code>`, recorded}, []string{guessed, none, cmd}},
		{"guessed", &knowledge.Entry{Service: "web", Port: 3000, Proposed: true}, web, []string{">web:3000<", guessed, cmd}, []string{recorded, none}},
		{"no entry, scan proposes one", nil, web, []string{">web:3000<", guessed, cmd}, []string{recorded, none, "Nobody recorded one"}},
		{"stale proposal of a mail catcher is guessed again", &knowledge.Entry{Service: "smtp4dev", Port: 80, Proposed: true},
			[]knowledge.Service{{Name: "smtp4dev", Image: "rnwood/smtp4dev", Ports: []string{"5000:80"}}, {Name: "web", Image: "node:22", Ports: []string{"3000:3000"}}},
			[]string{">web:3000<", guessed, cmd}, []string{"smtp4dev:80"}},
		{"no entry, no proposal", nil, nil, []string{"Nobody recorded one.", placeholders}, []string{guessed, none, recorded}},
		{"none", &knowledge.Entry{None: true}, nil, []string{none}, []string{cmd, placeholders, guessed}},
	} {
		e := newBrowserEnv(t)
		repo := e.readyRepo("svc")
		k := &knowledge.Knowledge{Schema: knowledge.CurrentSchema, Status: knowledge.StatusVerified, Entry: c.entry}
		k.Facts.Services = c.facts
		if err := verifiedFixture(k).Save(filepath.Join(repo, ".stackfork", "knowledge.json")); err != nil {
			t.Fatal(err)
		}
		has(t, c.name, e.page(repo, "configuration"), c.want, c.not)
	}
	e := newBrowserEnv(t)
	has(t, "nobody looked", e.page(e.needsLearnRepo("svc"), "configuration"), []string{"Not known yet."}, []string{recorded, guessed, none, placeholders})
}
