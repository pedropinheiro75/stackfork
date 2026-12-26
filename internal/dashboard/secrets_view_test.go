package dashboard_test

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/pedropinheiro75/stackfork/internal/cli"
	"github.com/pedropinheiro75/stackfork/internal/knowledge"
)

const hostileHint = `paste it <script>alert(1)</script> "quoted" & 'single' {{.}}`

// secretsOf is the configuration of a repository with declared and mapped secrets, and the
// part of it that has them.
func secretsOf(t *testing.T, e *browserEnv, repo string) (page, section string) {
	t.Helper()
	page = e.page(repo, "configuration")
	return page, regexp.MustCompile(`(?s)<section class="rp-set" aria-labelledby="rp-secrets-h">.*?</section>`).FindString(page)
}

func TestSecretsSectionRendersRowsWithoutValuesOrInputs(t *testing.T) {
	e, repo, opCalls := secretsEnv(t)
	k := &knowledge.Knowledge{Status: knowledge.StatusVerified, Secrets: []knowledge.SecretDecl{
		{Name: "NPM_TOKEN", Hint: hostileHint}, {Name: "UNMAPPED_KEY", Hint: "ask the platform team"}}}
	if err := verifiedFixture(k).Save(filepath.Join(repo, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	stubDialog(t, true, "", nil)
	page, section := secretsOf(t, e, repo)
	if section == "" {
		t.Fatal("no Secrets section on the page")
	}
	noValues(t, "page", page)
	noValues(t, "list", e.get("/fragments/repos").Body.String())
	for _, bad := range []string{"<input", "<textarea", `type="password"`, "<script>alert(1)"} {
		if strings.Contains(section, bad) {
			t.Errorf("section contains %q", bad)
		}
	}
	if !strings.Contains(section, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Errorf("hint is not escaped: %s", section)
	}
	for _, want := range []string{
		"NPM_TOKEN", "STRIPE_KEY", "UNMAPPED_KEY", "keychain:acme-npm-token", "op://Dev/acme-stripe/test-key",
		"Resolves", "Not checked", "Shell only", "Missing", `data-secrets-check`, `data-secret-set`,
		`data-key="rp/` + repo + `/secret/NPM_TOKEN/menu"`,
	} {
		if !strings.Contains(section, want) {
			t.Errorf("section lacks %q", want)
		}
	}
	// Set value is offered for keychain: rows only; never for op://.
	if n := strings.Count(section, "data-secret-set"); n != 2 { // NPM_TOKEN, NEW_TOKEN
		t.Errorf("data-secret-set appears %d times, want 2", n)
	}
	if n := countLines(t, opCalls); n != 0 {
		t.Fatalf("rendering the page ran op %d times", n)
	}
}

// Without a native dialog the row offers the command and no Set value button.
func TestSecretsSectionOffersCommandsWhenThereIsNoDialog(t *testing.T) {
	e, repo, _ := secretsEnv(t)
	stubDialog(t, false, "", nil)
	_, section := secretsOf(t, e, repo)
	if strings.Contains(section, "data-secret-set") {
		t.Error("Set value offered without a dialog")
	}
	if !strings.Contains(section, "stackfork secret set acme-npm-token") || !strings.Contains(section, "stackfork secret map") {
		t.Errorf("no copy commands: %s", section)
	}
}

// A name that fails validation never reaches the page: the config refuses it.
func TestSecretsHostileNameNeverRenders(t *testing.T) {
	e := newBrowserEnv(t)
	fakeKeychain(t, nil)
	repo := e.readyRepo("acme-web")
	var out, errBuf strings.Builder
	if code := cli.Run([]string{"secret", "map", repo, `"><img src=x onerror=alert(1)>=keychain:acme-x`}, &out, &errBuf); code == 0 {
		t.Fatal("map accepted a hostile name")
	}
	if page := e.page(repo, "configuration"); strings.Contains(page, "onerror") {
		t.Fatal("hostile name reached the page")
	}
}

// A start resolves the secrets before anything else, so they are its first step.
func TestStartupBeginsWithTheSecrets(t *testing.T) {
	e, repo, _ := secretsEnv(t)
	has(t, "steps that nobody recorded", e.page(repo, "configuration"), []string{"3 steps, read from the files"}, nil)
	hybridPlan(t, repo, "app")
	if n := e.steps(repo)["secrets"]; n.Command != "resolve secrets" || n.SkipReason != "" {
		t.Errorf("%+v", n)
	}
	has(t, "a step more", e.page(repo, "configuration"), []string{"2 steps, "}, nil)
	e = newBrowserEnv(t)
	fakeKeychain(t, nil)
	repo = e.readyRepo("acme-api")
	hybridPlan(t, repo, "app")
	if n := e.steps(repo)["secrets"]; n.SkipReason != "no secrets" {
		t.Errorf("a repository without secrets: %+v", n)
	}
	has(t, "nothing to resolve", e.page(repo, "configuration"), []string{"1 step, "}, nil)
}

// R4: a folder row names its source and folder, and the unmap command it
// copies targets the folder, not the repository.
func TestSecretsSectionShowsFolderSource(t *testing.T) {
	e, repo, _ := secretsEnv(t)
	k := &knowledge.Knowledge{Status: knowledge.StatusVerified, Secrets: []knowledge.SecretDecl{{Name: "FOLDER_TOK"}}}
	if err := verifiedFixture(k).Save(filepath.Join(repo, ".stackfork", "knowledge.json")); err != nil {
		t.Fatal(err)
	}
	folder := filepath.Dir(repo)
	var out, errBuf strings.Builder
	if code := cli.Run([]string{"secret", "map", folder, "FOLDER_TOK=keychain:acme-tok"}, &out, &errBuf); code != 0 {
		t.Fatal(errBuf.String())
	}
	_, section := secretsOf(t, e, repo)
	if !strings.Contains(section, `title="folder: `+folder+`"`) {
		t.Errorf("no folder source: %s", section)
	}
	if !regexp.MustCompile(`data-copy="stackfork secret unmap (&#39;)?` + regexp.QuoteMeta(folder) + `(&#39;)? FOLDER_TOK"`).MatchString(section) {
		t.Errorf("unmap does not target the folder: %s", section)
	}
}
