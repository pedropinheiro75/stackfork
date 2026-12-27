package dashboard_test

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/config"
)

const valueLike = "hunter2-value-canary-9"

type mapBody struct {
	Scope     string `json:"scope"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	Reference string `json:"reference"`
}

func mapped(t *testing.T, path string) map[string]string {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg.SecretsFor(path)
}

func mapEnv(t *testing.T) (*browserEnv, string) {
	t.Helper()
	e := newBrowserEnv(t)
	fakeKeychain(t, nil)
	return e, e.readyRepo("acme-web")
}

func TestSecretsMapRepoScope(t *testing.T) {
	e, repo := mapEnv(t)
	stubDialog(t, true, "", nil)
	rec := e.post("/api/secrets/map", mapBody{"repo", repo, "API_TOKEN", "keychain:acme-api-token"}, reqOpts{})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("map: %d %s", rec.Code, rec.Body.String())
	}
	if got := mapped(t, repo)["API_TOKEN"]; got != "keychain:acme-api-token" {
		t.Fatalf("config holds %q", got)
	}
	// The item does not exist yet: the page is told to offer Set value.
	if !strings.Contains(rec.Body.String(), `"missing":true`) || !strings.Contains(rec.Body.String(), `"can_set":true`) {
		t.Errorf("no Set value offer: %s", rec.Body.String())
	}
	rec = e.post("/api/secrets/map", mapBody{"repo", repo, "OP_KEY", "op://Dev/acme/key"}, reqOpts{})
	if rec.Code != 200 || strings.Contains(rec.Body.String(), `"missing":true`) {
		t.Errorf("op:// reference: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSecretsMapFolderScope(t *testing.T) {
	e, repo := mapEnv(t)
	folder := filepath.Dir(repo)
	rec := e.post("/api/secrets/map", mapBody{"folder", folder, "FOLDER_TOK", "keychain:acme-tok"}, reqOpts{})
	if rec.Code != 200 {
		t.Fatalf("map: %d %s", rec.Code, rec.Body.String())
	}
	if got := mapped(t, folder)["FOLDER_TOK"]; got != "keychain:acme-tok" {
		t.Fatalf("config holds %q", got)
	}
}

func TestSecretsMapRefusals(t *testing.T) {
	e, repo := mapEnv(t)
	home, _ := os.UserHomeDir()
	for _, c := range []struct {
		why  string
		body mapBody
		code int
		in   string // the refusal says this
	}{
		{"bad name", mapBody{"repo", repo, "lower-case", "keychain:x"}, 400, ""},
		{"value-like reference", mapBody{"repo", repo, "API_TOKEN", valueLike}, 400, "not a reference"},
		{"folder at home", mapBody{"folder", home, "API_TOKEN", "keychain:x"}, 400, "home"},
		{"folder at root", mapBody{"folder", "/", "API_TOKEN", "keychain:x"}, 400, "root"},
		{"missing folder", mapBody{"folder", filepath.Join(e.root, "nope"), "API_TOKEN", "keychain:x"}, 400, "does not exist"},
		{"inside a repo", mapBody{"folder", filepath.Join(repo, ".stackfork"), "API_TOKEN", "keychain:x"}, 400, "inside the repository"},
		{"repo scope, not a scanned repo", mapBody{"repo", "/etc", "API_TOKEN", "keychain:x"}, 403, ""},
		{"unknown scope", mapBody{"nowhere", repo, "API_TOKEN", "keychain:x"}, 400, ""},
	} {
		rec := e.post("/api/secrets/map", c.body, reqOpts{})
		if rec.Code != c.code || strings.Contains(rec.Body.String(), valueLike) || !strings.Contains(rec.Body.String(), c.in) {
			t.Errorf("%s: %d %s", c.why, rec.Code, rec.Body.String())
		}
	}
	if m := mapped(t, repo); len(m) != 0 {
		t.Errorf("a refusal wrote %v", m)
	}
}

func TestSecretsMapAndUnmapNeedTokenAndOrigin(t *testing.T) {
	e, repo := mapEnv(t)
	mapTestSecret(t, repo, "KEEP_ME", "keychain:keep")
	for _, p := range []struct {
		path string
		body any
	}{
		{"/api/secrets/map", mapBody{"repo", repo, "API_TOKEN", "keychain:x"}},
		{"/api/secrets/unmap", map[string]string{"path": repo, "name": "KEEP_ME"}},
	} {
		for _, o := range []reqOpts{{noToken: true}, {origin: "http://evil.example"}} {
			if rec := e.post(p.path, p.body, o); rec.Code != 403 {
				t.Errorf("%s %+v: %d", p.path, o, rec.Code)
			}
		}
		if rec := e.get(p.path); rec.Code != 405 {
			t.Errorf("GET %s: %d", p.path, rec.Code)
		}
	}
	if m := mapped(t, repo); len(m) != 1 || m["KEEP_ME"] == "" {
		t.Fatalf("a forged call changed the map: %v", m)
	}
}

func TestSecretsUnmap(t *testing.T) {
	e, repo := mapEnv(t)
	folder := filepath.Dir(repo)
	mapTestSecret(t, repo, "API_TOKEN", "keychain:a")
	mapTestSecret(t, folder, "FOLDER_TOK", "keychain:b")
	unmap := func(path, name, saw string) *httptest.ResponseRecorder {
		return e.post("/api/secrets/unmap", map[string]string{"path": path, "name": name, "reference": saw}, reqOpts{})
	}
	for _, c := range []struct{ path, name, ref string }{{repo, "API_TOKEN", "keychain:a"}, {folder, "FOLDER_TOK", "keychain:b"}} {
		// somebody mapped it again since the page asked: nobody agreed to remove that one
		for _, saw := range []string{"", "env:OLD"} {
			if rec := unmap(c.path, c.name, saw); rec.Code != 409 || !strings.Contains(rec.Body.String(), c.name+" points to something else by now") || strings.Count(rec.Body.String(), "{") != 1 {
				t.Errorf("unmap %s after %q: %d %s", c.name, saw, rec.Code, rec.Body)
			}
			if got := mapped(t, c.path)[c.name]; got != c.ref {
				t.Fatalf("%s is %q", c.name, got)
			}
		}
		if rec := unmap(c.path, c.name, c.ref); rec.Code != 200 {
			t.Fatalf("unmap %s: %d %s", c.name, rec.Code, rec.Body.String())
		}
		if len(mapped(t, c.path)) != 0 {
			t.Errorf("%s still mapped", c.name)
		}
	}
	if rec := unmap(repo, "API_TOKEN", "keychain:a"); rec.Code != 404 {
		t.Errorf("unmapping what is not mapped: %d", rec.Code)
	}
}

// A new item of the keychain belongs to one secret. The server names it, so that two
// repositories with one name do not share a value, and nobody writes a value into a name.
func TestSecretsMapToANewItem(t *testing.T) {
	e := newBrowserEnv(t)
	items := fakeKeychain(t, map[string]string{"acme-web-old-token": "x"})
	repo := e.readyRepo("acme-web")
	twin := e.readyRepo("clients/acme-web")
	folder := filepath.Dir(twin)
	stubDialog(t, true, "", nil)
	add := func(scope, path, name string) (reference string, missing bool) {
		t.Helper()
		rec := e.post("/api/secrets/map", map[string]any{"scope": scope, "path": path, "name": name, "new_item": true}, reqOpts{})
		var got struct {
			Reference string `json:"reference"`
			Missing   bool   `json:"missing"`
			CanSet    bool   `json:"can_set"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 || !got.CanSet {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
		if now := mapped(t, path)[name]; now != got.Reference {
			t.Errorf("%s is %q, and the answer says %q", name, now, got.Reference)
		}
		return got.Reference, got.Missing
	}
	first, missing := add("repo", repo, "API_TOKEN")
	if first != "keychain:acme-web-api-token" || !missing {
		t.Errorf("%s, missing %v", first, missing)
	}
	// the other one gets an item of its own, and it is the same one every time
	second, missing := add("repo", twin, "API_TOKEN")
	if !regexp.MustCompile(`^keychain:acme-web-api-token-[0-9a-f]{6}$`).MatchString(second) || !missing {
		t.Errorf("%s, missing %v", second, missing)
	}
	if again, _ := add("repo", twin, "API_TOKEN"); again != second {
		t.Errorf("%s, then %s", second, again)
	}
	if again, _ := add("repo", repo, "API_TOKEN"); again != first {
		t.Errorf("%s, then %s", first, again)
	}
	// an item that is in the keychain already is somebody's
	if ref, _ := add("repo", repo, "OLD_TOKEN"); !strings.HasPrefix(ref, "keychain:acme-web-old-token-") {
		t.Error(ref)
	}
	// with its value it stays the item of this secret
	if err := os.WriteFile(filepath.Join(items, "items", "acme-web-api-token"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if again, missing := add("repo", repo, "API_TOKEN"); again != first || missing {
		t.Errorf("%s, missing %v", again, missing)
	}
	if ref, _ := add("folder", folder, "SMTP_PASSWORD"); ref != "keychain:clients-smtp-password" {
		t.Error(ref)
	}
	// the rules are the ones of every mapping
	if rec := e.post("/api/secrets/map", map[string]any{"scope": "repo", "path": repo, "name": "bad name", "new_item": true}, reqOpts{}); rec.Code != 400 || len(mapped(t, repo)) != 2 {
		t.Errorf("a bad name: %d %s", rec.Code, rec.Body)
	}
}

// An item can be there without a mapping, and a mapping without an item: a new item has a name
// that neither of them uses. When the keychain does not say, nothing is mapped.
func TestSecretsANewItemHasANameOfItsOwn(t *testing.T) {
	e := newBrowserEnv(t)
	items := fakeKeychain(t, map[string]string{"acme-web-api-token": "x"})
	item := func(ref string) string {
		return filepath.Join(items, "items", strings.TrimPrefix(ref, "keychain:"))
	}
	put := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	repo := e.readyRepo("acme-web")
	stubDialog(t, true, "", nil)
	add := func() (int, string) {
		t.Helper()
		rec := e.post("/api/secrets/map", map[string]any{"scope": "repo", "path": repo, "name": "API_TOKEN", "new_item": true}, reqOpts{})
		return rec.Code, rec.Body.String()
	}
	seen := map[string]bool{}
	next := func() string {
		t.Helper()
		mapTestSecret(t, repo, "API_TOKEN", "keychain:something-else")
		code, body := add()
		ref := mapped(t, repo)["API_TOKEN"]
		if code != 200 || seen[ref] || !regexp.MustCompile(`^keychain:acme-web-api-token-[0-9a-f]{6}$`).MatchString(ref) {
			t.Fatalf("%q after %v: %d %s", ref, seen, code, body)
		}
		seen[ref] = true
		return ref
	}
	put(item(next()), "x")                     // in the keychain, and mapped by nobody
	mapTestSecret(t, repo, "BY_HAND", next())  // the other way round
	mapTestSecret(t, repo, "THE_SAME", next()) // and one that two secrets had
	if code, body := add(); code != 200 || seen[mapped(t, repo)["API_TOKEN"]] {
		t.Errorf("%d %s", code, body)
	}

	// what is its own stays, with a better name free and a keychain that says nothing
	own := next()
	if err := os.Remove(item("acme-web-api-token")); err != nil {
		t.Fatal(err)
	}
	put(filepath.Join(items, "locked"), "")
	if code, body := add(); code != 200 || mapped(t, repo)["API_TOKEN"] != own {
		t.Errorf("%s: %d %s", own, code, body)
	}
	mapTestSecret(t, repo, "API_TOKEN", "keychain:something-else")
	if code, body := add(); code != 400 || !strings.Contains(body, "does not say if it has acme-web-api-token already (locked), so nothing was mapped") || mapped(t, repo)["API_TOKEN"] != "keychain:something-else" {
		t.Errorf("a locked keychain: %d %s", code, body)
	}
	if err := os.Remove(filepath.Join(items, "locked")); err != nil {
		t.Fatal(err)
	}
	if code, body := add(); code != 200 || mapped(t, repo)["API_TOKEN"] != "keychain:acme-web-api-token" {
		t.Errorf("%d %s", code, body)
	}

	put(filepath.Join(items, "security"), "#!/bin/sh\nexit 0\n")
	mapTestSecret(t, repo, "API_TOKEN", "keychain:something-else")
	if code, body := add(); code != 400 || !strings.Contains(body, "it has every new item, so nothing was mapped") || mapped(t, repo)["API_TOKEN"] != "keychain:something-else" {
		t.Errorf("a keychain with everything: %d %s", code, body)
	}
}

// Set value works for a folder mapping too: the dialog names the folder.
func TestSecretsSetForAFolderMapping(t *testing.T) {
	e, repo := mapEnv(t)
	folder := filepath.Dir(repo)
	mapTestSecret(t, folder, "FOLDER_TOK", "keychain:acme-tok")
	asked := stubDialog(t, true, typedValue, nil)
	rec := e.post("/api/secrets/set", map[string]string{"repo": folder, "name": "FOLDER_TOK"}, reqOpts{})
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) || strings.Contains(rec.Body.String(), typedValue) {
		t.Fatalf("set: %d %s", rec.Code, rec.Body.String())
	}
	if len(*asked) != 1 || (*asked)[0] != filepath.Base(folder)+"|FOLDER_TOK|acme-tok" {
		t.Fatalf("dialog asked: %v", *asked)
	}
}
