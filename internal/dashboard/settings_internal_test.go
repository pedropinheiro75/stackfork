package dashboard

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pedropinheiro75/stackfork/internal/config"
	"github.com/pedropinheiro75/stackfork/internal/lifecycle"
	"github.com/pedropinheiro75/stackfork/internal/repos"
)

// Every row says what is set now, and each control has a key that names it.
func TestSettingsParts(t *testing.T) {
	page := settingsPage{
		File:    "/home/x/config <1>.json",
		Folders: []scannedFolder{{"/src/acme", 3, false}, {"/src/one", 1, false}, {"/src/<new>", -1, false}, {"/src/none", 0, false}, {"/src/gone", 0, true}},
		Skip:    []string{"archive", `a"b`}, Depths: depthOptions(2), Resume: true, Addresses: addressOptions(&config.Config{Hostname: "{worktree}"}),
		Secrets: []secretView{{Key: "settings/secret//src/KEY", secretJSON: secretJSON{SecretRow: lifecycle.SecretRow{Name: "KEY", Reference: "op://a/b/c"}}, Repo: "/src", At: "/src"}},
	}
	html := func() string {
		var b bytes.Buffer
		if err := indexTemplate.ExecuteTemplate(&b, "settings-parts", page); err != nil {
			t.Fatal(err)
		}
		return icons.ReplaceAllString(b.String(), "")
	}
	folder := func(path, says string) string {
		return `<div class="set-folder"><span class="mono" title="` + path + `">` + path + `</span>` + says + `<button type="button" class="btn btn-small btn-ghost" data-key="settings/folder/` + path + `" data-config-op="remove-root" data-value="` + path + `" aria-label="Remove ` + path + `">Remove</button></div>`
	}
	note := func(says string) string { return `<span class="bp-note">` + says + `</span>` }
	lacks(t, "Settings", html(),
		`<div data-part="settings-file"><span class="mono" title="/home/x/config &lt;1&gt;.json">/home/x/config &lt;1&gt;.json</span><button type="button" class="icon-btn" data-key="settings/file" data-copy="/home/x/config &lt;1&gt;.json"`,
		`<div data-part="settings-folders">`+folder("/src/acme", note("3 repositories"))+folder("/src/one", note("1 repository"))+folder("/src/&lt;new&gt;", note("Scanning&hellip;"))+folder("/src/none", note("0 repositories"))+folder("/src/gone", `<span class="state state-failed">Not on the disk</span>`)+`</div>`,
		`<div data-part="settings-skip"><span class="tag mono">archive<button type="button" data-key="settings/skip/archive" data-config-op="remove-exclude" data-value="archive" aria-label="Do not skip archive" title="Do not skip it"></button></span><span class="tag mono">a&#34;b<button type="button" data-key="settings/skip/a&#34;b"`,
		`<div data-part="settings-depth"><label><span class="bp-note">Levels deep</span> <span class="select"><select data-key="settings/depth" data-config-op="set-max-depth"><option value="1">1</option><option value="2" selected>2</option><option value="3">3</option>`, `<option value="12">12</option></select></span></label></div>`,
		`<div data-part="settings-resume"><button type="button" class="switch" role="switch" aria-checked="true" aria-labelledby="set-resume-h" data-key="settings/resume" data-resume="off"><span class="switch-track" aria-hidden="true"><span class="switch-thumb"></span></span><span class="bp-note">On</span></button></div>`,
		`<div data-part="settings-address"><span class="select"><select data-key="settings/address" data-config-op="set-hostname" aria-labelledby="set-address-h"><option value="{app}-{worktree}">App and worktree</option>`, `<option value="{worktree}" selected>Worktree</option>`, `</select></span><code class="mono">feature-invoices.localhost</code></div>`,
		`<div data-part="settings-secrets"><table>`, `data-key="settings/secret//src/KEY/menu"`,
		`</table><p><button type="button" class="btn" data-key="settings/secrets/add" data-secret-add>Add secret</button><button type="button" class="btn btn-ghost" data-key="settings/secrets/check" data-secrets-check title="Reads each reference once. 1Password may ask you to unlock it">Check all</button></p></div>`)
	keys := map[string]bool{}
	for _, m := range keyOf.FindAllStringSubmatch(html(), -1) {
		if keys[m[1]] {
			t.Errorf("two controls have the key %s", m[1])
		}
		keys[m[1]] = true
	}

	page = settingsPage{Depths: depthOptions(6), Addresses: addressOptions(&config.Config{})}
	lacks(t, "nothing set", html(), `<div data-part="settings-folders"><p class="muted">No folder yet. Add the one that has your repositories.</p></div><div data-part="settings-skip"></div>`, `aria-checked="false"`, `data-resume="on">`, `<span class="bp-note">Off</span>`, `<div data-part="settings-secrets"><p class="muted">No secrets.`, `data-secret-add>Add secret</button></p></div>`)
	if strings.Contains(html(), "data-secrets-check") {
		t.Error("there is nothing to check")
	}
}

// A row of a secret has a button for what it waits for: a reference, or a value.
func TestTheRowsOfSecrets(t *testing.T) {
	here := t.TempDir()
	repo := filepath.Join(here, "acme <web>")
	if err := os.MkdirAll(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	row := func(at, name, ref, status string, canSet bool) secretView {
		r := secretJSON{SecretRow: lifecycle.SecretRow{Name: name, Reference: ref, Status: status, Detail: "it <says>"}, CanSet: canSet}
		return secretView{secretJSON: r, Key: "k/" + name, Chip: secretChip(r), Repo: repo, App: "acme", Folder: "~/src", At: at}
	}
	rowHTML := func(v secretView) string {
		var b bytes.Buffer
		if err := indexTemplate.ExecuteTemplate(&b, "secret-table", []secretView{v}); err != nil {
			t.Fatal(err)
		}
		_, out, _ := strings.Cut(icons.ReplaceAllString(strings.NewReplacer(html.EscapeString(here), "H", here, "H").Replace(b.String()), ""), "<tbody><tr>")
		return strings.TrimSuffix(out, "</tr></tbody></table>")
	}
	menu := func(name string, items ...string) string {
		return `<div class="menu-anchor"><button type="button" class="icon-btn" data-key="k/` + name + `/menu" aria-haspopup="menu" aria-expanded="false" aria-label="More actions for ` + name + `" title="More actions"></button><div class="menu" role="menu" hidden>` + strings.Join(items, "") + `</div></div></div></td>`
	}
	copies := func(key, command, says string) string {
		return `<button type="button" role="menuitem" class="menu-item" tabindex="-1" data-key="k/` + key + `" data-copy="` + command + `" title="` + command + `"><span class="menu-label">Copy the command that ` + says + ` it</span></button>`
	}
	asks := ` title="Opens a dialog of this machine. The value does not pass through this page"`
	sets := `<button type="button" role="menuitem" class="menu-item" tabindex="-1" data-key="k/NPM/menu/set" data-secret-set data-repo="H/acme &lt;web&gt;" data-name="NPM"` + asks + `><span class="menu-label">Set value&hellip;</span></button>`
	unmaps := func(name, path, ref, where string) string {
		return `<button type="button" role="menuitem" class="menu-item menu-item-danger" tabindex="-1" data-key="k/` + name + `/menu/unmap" data-secret-unmap data-path="` + path + `" data-name="` + name + `" data-ref="` + ref + `" data-where="` + where + `"><span class="menu-label">Unmap&hellip;</span></button>`
	}
	noted := row(here, "KEY", "op://Dev/a/key", "resolves", false)
	noted.Note, noted.Source, noted.From = "for <npm>", "folder", "~/x"
	for name, c := range map[string]struct {
		v    secretView
		want string
	}{
		"nobody mapped it": {row("", "NEW", "", "missing", false), `<th scope="row"><span class="mono">NEW</span></th><td><span class="bp-note">not mapped on this machine</span></td><td><span class="state state-failed" title="no reference on this machine; map it with stackfork secret map">Missing</span></td>` +
			`<td><div class="set-acts"><button type="button" class="btn btn-small" data-key="k/NEW/map" data-secret-add data-secret="NEW" data-repo="H/acme &lt;web&gt;" data-name="acme" data-folder="~/src" aria-label="Map NEW">Map&hellip;</button>` +
			menu("NEW", copies("NEW/menu/map", "stackfork secret map &#39;H/acme &lt;web&gt;&#39; &#39;NEW=REF&#39;", "maps"))},
		"its item has no value": {row(repo, "NPM", "keychain:acme-npm", "missing", true), `<th scope="row"><span class="mono">NPM</span></th><td><code class="mono">keychain:acme-npm</code></td><td><span class="state state-failed" title="it &lt;says&gt;">Missing</span></td>` +
			`<td><div class="set-acts"><button type="button" class="btn btn-small" data-key="k/NPM/set" data-secret-set data-repo="H/acme &lt;web&gt;" data-name="NPM" aria-label="Set the value of NPM"` + asks + `>Set value&hellip;</button>` +
			menu("NPM", sets, copies("NPM/menu/setcmd", "printenv VAR | stackfork secret set acme-npm", "sets"), copies("NPM/menu/map", "stackfork secret map &#39;H/acme &lt;web&gt;&#39; &#39;NPM=keychain:acme-npm&#39;", "maps"), unmaps("NPM", "H/acme &lt;web&gt;", "keychain:acme-npm", "H/acme &lt;web&gt;"))},
		"it has one": {row(repo, "NPM", "keychain:acme-npm", "resolves", true), `<th scope="row"><span class="mono">NPM</span></th><td><code class="mono">keychain:acme-npm</code></td><td><span class="state state-ok">Resolves</span></td><td><div class="set-acts">` +
			menu("NPM", sets, copies("NPM/menu/setcmd", "printenv VAR | stackfork secret set acme-npm", "sets"), copies("NPM/menu/map", "stackfork secret map &#39;H/acme &lt;web&gt;&#39; &#39;NPM=keychain:acme-npm&#39;", "maps"), unmaps("NPM", "H/acme &lt;web&gt;", "keychain:acme-npm", "H/acme &lt;web&gt;"))},
		"a folder maps it": {noted, `<th scope="row"><span class="mono">KEY</span><span class="bp-note">for &lt;npm&gt;</span></th><td><code class="mono" title="folder: ~/x">op://Dev/a/key</code></td><td><span class="state state-ok">Resolves</span></td><td><div class="set-acts">` +
			menu("KEY", copies("KEY/menu/map", "stackfork secret map &#39;H&#39; &#39;KEY=op://Dev/a/key&#39;", "maps"), unmaps("KEY", "H", "op://Dev/a/key", "Every repository in H"))},
	} {
		if got := rowHTML(c.v); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, c.want)
		}
	}
	mapped := row(repo, "A", "op://a/b/c", "", false)
	if mapped.Source = "map"; mapped.Origin() != "map" {
		t.Error(mapped.Origin())
	}
}

// One check at a time, of a repository or of the machine: two could ask 1Password for the same
// item.
func TestOneCheckAtATime(t *testing.T) {
	t.Setenv("STACKFORK_CONFIG_DIR", t.TempDir())
	s := emptyServer(t)
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	if err := (&config.Config{Roots: []string{filepath.Dir(repo)}}).Save(); err != nil {
		t.Fatal(err)
	}
	s.repos.res, s.repos.at = &repos.Result{Repos: []repos.Repo{{Name: "acme", Path: repo}}}, time.Now()
	check := func(body string) string {
		req := httptest.NewRequest("POST", "/api/secrets/check", strings.NewReader(body))
		req.Header.Set("X-Stackfork-Token", s.Token)
		req.Header.Set("Origin", fmt.Sprintf("http://127.0.0.1:%d", s.Port))
		rec := httptest.NewRecorder()
		s.handleSecretsCheck(rec, req)
		return fmt.Sprint(rec.Code, " ", strings.TrimSpace(rec.Body.String()))
	}
	named, _ := json.Marshal(map[string]string{"repo": repo})
	one := string(named)
	s.secrets.check.Lock()
	for _, body := range []string{`{"all":true}`, one} {
		if got := check(body); !strings.HasPrefix(got, "409 ") || !strings.Contains(got, "a check is already running") || strings.Count(got, "{") != 1 {
			t.Error(body, got)
		}
	}
	s.secrets.check.Unlock()
	for range 2 {
		if got := check(`{"all":true}`); got != `200 {"repo":"","secrets":[]}` {
			t.Error(got)
		}
		if got := check(one); !strings.HasPrefix(got, "200 ") || !strings.HasSuffix(got, `"secrets":[]}`) {
			t.Error(got)
		}
	}
	path, _ := config.Path()
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := check(`{"all":true}`); !strings.HasPrefix(got, "500 ") || strings.Count(got, `"ok"`) != 1 || strings.Contains(got, "secrets\":") {
		t.Error(got)
	}
}

// A folder has the number of the last scan, and says when it is not there.
func TestTheFoldersOfSettings(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	there, late, gone := filepath.Join(dir, "there"), filepath.Join(dir, "late"), filepath.Join(dir, "gone")
	for _, d := range []string{there, late} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	got := foldersOf(&config.Config{Roots: []string{there, late, gone}}, repos.Result{Roots: []repos.RootInfo{{Path: gone}, {Path: there, Repos: 4}, {Path: "/not/mine", Repos: 9}}})
	want := []scannedFolder{{there, 4, false}, {late, -1, false}, {gone, 0, true}}
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("%+v, want %+v", got[i], want[i])
		}
	}
}

func TestAddressOptions(t *testing.T) {
	for _, c := range []struct {
		set, value, text, example string
		n                         int
	}{
		{"", "{app}-{worktree}", "App and worktree", "acme-web-feature-invoices.localhost", 5},
		{"{worktree}", "{worktree}", "Worktree", "feature-invoices.localhost", 5},
		{"{app}-{worktree}-{hash}", "{app}-{worktree}-{hash}", "App, worktree and a random end", "acme-web-feature-invoices-977bbb347841.localhost", 5},
		{"dev-{worktree}", "dev-{worktree}", "dev-{worktree}", "dev-feature-invoices.localhost", 6}, // somebody wrote it in the file
	} {
		opts := addressOptions(&config.Config{Hostname: c.set})
		chosen := []addressOption{}
		for _, o := range opts {
			if o.Selected {
				chosen = append(chosen, o)
			}
		}
		if len(opts) != c.n || len(chosen) != 1 || chosen[0] != (addressOption{c.value, c.text, c.example, true}) {
			t.Errorf("%q: %d options, %+v", c.set, len(opts), chosen)
		}
		if got := (settingsPage{Addresses: opts}).Example(); got != c.example {
			t.Errorf("%q: %s", c.set, got)
		}
	}
	if got := (settingsPage{}).Example(); got != "" {
		t.Error(got)
	}
}

func TestDepthOptions(t *testing.T) {
	for _, now := range []int{1, 6, maxDepth} {
		opts := depthOptions(now)
		if len(opts) != 12 || opts[0].N != 1 || opts[11].N != 12 {
			t.Fatal(opts)
		}
		for _, o := range opts {
			if o.Selected != (o.N == now) {
				t.Errorf("%d: %+v", now, o)
			}
		}
		if err := (&config.Config{}).SetMaxDepth(now); err != nil {
			t.Error(err)
		}
	}
	if (&config.Config{}).SetMaxDepth(maxDepth+1) == nil {
		t.Error("the configuration takes more than the page offers")
	}
	if opts := depthOptions(20); len(opts) != 13 || opts[11].Selected || opts[12] != (depthOption{20, true}) {
		t.Errorf("a depth that is only in the file: %v", opts)
	}
}
