package dashboard_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// settingsSecrets is the part of Settings that has them, the last one.
func settingsSecrets(t *testing.T, e *browserEnv) string {
	t.Helper()
	page := e.get("/fragments/settings").Body.String()
	_, part, ok := strings.Cut(page, `<div data-part="settings-secrets">`)
	if !ok {
		t.Fatalf("no secrets in Settings: %s", page)
	}
	return part
}

func TestSettingsListsRepoAndFolderMappings(t *testing.T) {
	e, repo := mapEnv(t)
	folder := filepath.Dir(repo)
	mapTestSecret(t, repo, "API_TOKEN", "keychain:acme-api-token")
	mapTestSecret(t, folder, "FOLDER_TOK", "op://Dev/acme/tok")
	mapTestSecret(t, repo, "SHELL_TOK", "env:ACME_SHELL")
	stubDialog(t, true, "", nil)
	sec := settingsSecrets(t, e)
	for _, want := range []string{
		"keychain:acme-api-token", "op://Dev/acme/tok", "env:ACME_SHELL", "Missing", "Not checked", "Shell only",
		`API_TOKEN</span><span class="bp-note">` + repo + `</span>`, `FOLDER_TOK</span><span class="bp-note">Every repository in ` + folder + `</span>`,
		`data-secret-set data-repo="` + repo + `" data-name="API_TOKEN"`, `data-secret-unmap data-path="` + folder + `" data-name="FOLDER_TOK" data-ref="op://Dev/acme/tok"`,
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("section lacks %q:\n%s", want, sec)
		}
	}
	if n := strings.Count(sec, "data-secret-set"); n != 2 { // only the keychain: ref takes a value, in its row and in its menu
		t.Errorf("%d ways to set a value, want 2", n)
	}
	for _, bad := range []string{"<input", "<textarea", `type="password"`} {
		if strings.Contains(sec, bad) {
			t.Errorf("section contains %q", bad)
		}
	}
}

// The page asks for this every few seconds: it looks one time at an item of the keychain, and
// not again for a while.
func TestSettingsLooksOnceAtAnItem(t *testing.T) {
	e := newBrowserEnv(t)
	items := fakeKeychain(t, nil)
	repo := e.readyRepo("acme-web")
	mapTestSecret(t, repo, "A_TOKEN", "keychain:acme")
	mapTestSecret(t, filepath.Dir(repo), "B_TOKEN", "keychain:acme")
	mapTestSecret(t, repo, "C_TOKEN", "npmrc:"+filepath.Join(t.TempDir(), "gone.npmrc")+"#registry.npmjs.org")
	looked := filepath.Join(items, "args.rec")
	if err := os.WriteFile(looked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if sec := settingsSecrets(t, e); strings.Count(sec, `<span class="state state-failed">`) != 2 || strings.Count(sec, "gone.npmrc: no such file") != 1 {
			t.Fatal(sec)
		}
	}
	if n := countLines(t, looked); n != 1 {
		t.Errorf("it looked %d times", n)
	}
}

func TestSettingsSecretsEmptyState(t *testing.T) {
	e, _ := mapEnv(t)
	sec := settingsSecrets(t, e)
	if !strings.Contains(sec, "data-secret-add") || strings.Contains(sec, "<table") {
		t.Errorf("empty state: %s", sec)
	}
	if !strings.Contains(sec, "No secrets.") {
		t.Errorf("no empty line: %s", sec)
	}
}

func TestAPageWithoutSecretsHasTheWayToAddOne(t *testing.T) {
	e := newBrowserEnv(t)
	fakeKeychain(t, nil)
	repo := e.readyRepo("acme-api")
	_, section := secretsOf(t, e, repo)
	if section == "" {
		t.Fatal("a repo without secrets shows no section")
	}
	for _, want := range []string{"No secrets", "data-secret-add", `data-repo="` + repo + `"`} {
		if !strings.Contains(section, want) {
			t.Errorf("section lacks %q: %s", want, section)
		}
	}
	if strings.Contains(section, "data-secrets-check") {
		t.Error("Check offered with nothing to check")
	}
}
