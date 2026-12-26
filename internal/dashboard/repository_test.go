package dashboard_test

import (
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/config"
)

// The page of a repository comes by its name, one tab at a time. Two with one name need
// the path besides.
func TestRepositoryEndpoint(t *testing.T) {
	e := newBrowserEnv(t)
	repo := e.readyRepo("acme & <co>")
	gitIn(t, repo, "branch", "fix/one")
	one, two := scratchRepoAt(t, filepath.Join(e.root, "x", "twin")), scratchRepoAt(t, filepath.Join(e.root, "y", "twin"))
	e.rescan()
	name := "name=" + url.QueryEscape("acme & <co>")
	parts := func(body string) string {
		var out []string
		for _, id := range []string{"rp-head", "rp-notices", "rp-branches", "rp-config"} {
			if strings.Contains(body, `<div data-part="`+id+`">`) {
				out = append(out, id)
			}
		}
		return strings.Join(out, " ")
	}
	for tab, want := range map[string]string{"branches": "rp-head rp-notices rp-branches", "startup": "rp-head rp-notices", "resources": "rp-head rp-notices", "configuration": "rp-head rp-notices rp-config"} {
		rec := e.get("/fragments/repository?" + name + "&tab=" + tab)
		body := rec.Body.String()
		if rec.Code != 200 || parts(body) != want || rec.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Errorf("%s: %d %v %s", tab, rec.Code, rec.Header(), parts(body))
		}
		if !strings.Contains(body, `>acme &amp; &lt;co&gt;</h1>`) || strings.Contains(body, "<co>") || !strings.Contains(body, `href="#project/acme%20&amp;%20%3Cco%3E?path=`) {
			t.Errorf("%s: the name of the folder:\n%s", tab, body)
		}
	}
	if body := e.get("/fragments/repository?" + name + "&tab=branches").Body.String(); !strings.Contains(body, `aria-label="main"`) || !strings.Contains(body, `aria-label="fix/one"`) || !strings.Contains(body, `<span class="tab-n">2</span>`) {
		t.Errorf("its branches:\n%s", body)
	}
	for query, want := range map[string]int{
		name + "&tab=files": 400, name: 400, "name=gone&tab=branches": 404, "tab=branches": 404, name + "&path=" + url.QueryEscape(one) + "&tab=branches": 404,
		"name=twin&tab=branches": 409, "name=twin&tab=branches&path=" + url.QueryEscape(one): 200, "name=twin&tab=startup&path=" + url.QueryEscape(two): 200,
	} {
		if rec := e.get("/fragments/repository?" + query); rec.Code != want || strings.Contains(rec.Body.String(), "data-part") != (want == 200) {
			t.Errorf("%s: %d, want %d: %s", query, rec.Code, want, rec.Body)
		}
	}

	// what Configuration changes is there at the next look
	e.withPlan(repo)
	if body := e.get("/fragments/repository?" + name + "&tab=configuration").Body.String(); !strings.Contains(body, `/mode/container" checked>`) {
		t.Errorf("the usual mode:\n%s", body)
	}
	if rec := e.post("/api/config", map[string]string{"op": "set-mode", "value": repo + "=hybrid"}, reqOpts{}); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if body := e.get("/fragments/repository?" + name + "&tab=configuration").Body.String(); !strings.Contains(body, `/mode/hybrid" checked>`) || !strings.Contains(body, `data-notice="trust"`) {
		t.Errorf("another mode, whose steps nobody trusts:\n%s", body)
	}
}

// What the page says about its environments, its secrets and its settings is what they are.
func TestRepositoryEndpointReadsTheRepository(t *testing.T) {
	e, repo, _ := projectFixture(t)
	e.withLiveOps(t, true, nil)
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(cfg.Map(repo, "NPM_TOKEN", "keychain:npm"), cfg.SetLive(repo), cfg.Save()); err != nil {
		t.Fatal(err)
	}
	e.rescan()
	page := func(tab string) string { return e.get("/fragments/repository?name=acme&tab=" + tab).Body.String() }
	has := func(tab string, want ...string) {
		t.Helper()
		body := page(tab)
		for _, w := range want {
			if !strings.Contains(body, w) {
				t.Errorf("%s lacks %q:\n%s", tab, w, body)
			}
		}
	}
	has("startup", `data-name="acme" data-ready="1"`, `aria-checked="true" data-live-op="off"`, `Stopped</span>`) // both of them
	has("branches", `href="#environment/sf-acme-1"`, `href="#environment/sf-acme-feature-2/runs/1"`, `Failed at migrate</span>`, `title="backup/old"`)
	has("configuration", `>NPM_TOKEN<`, `<option value="off">do nothing</option>`, "3 steps, verified")
}
