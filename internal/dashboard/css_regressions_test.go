package dashboard_test

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A class with its own display beats the browser's [hidden] rule: a button that
// the page hid once stayed in sight. One rule for every element ends that.
func TestHiddenAlwaysHides(t *testing.T) {
	srv := newTestServer(t)
	rec := doRequest(srv, "GET", "/static/app.css", "127.0.0.1:55123", nil)
	if !strings.Contains(rec.Body.String(), "\n[hidden] { display: none !important; }\n") {
		t.Fatal("app.css needs the rule that hides every [hidden] element")
	}
}

// The name of a branch in the list goes to its page. It reads as a name: without a rule
// of its own the browser made it blue and underlined.
func TestTheNameOfABranchIsNoPlainLink(t *testing.T) {
	srv := newTestServer(t)
	css := doRequest(srv, "GET", "/static/app.css", "127.0.0.1:55123", nil).Body.String()
	if !strings.Contains(css, "\n.twig-branch a { color: inherit; text-decoration: none; }\n") {
		t.Error("app.css needs a rule for the link in the name of a branch")
	}
}

// A rule about one element that looks at [hidden] of another one makes WebKit go
// through the page each time that a row hides: a search in 2,000 log lines took a second.
func TestNoRuleLooksAtHiddenOfAnotherElement(t *testing.T) {
	files, err := filepath.Glob("static/*.css")
	if err != nil || len(files) < 3 {
		t.Fatal(files, err)
	}
	slow := regexp.MustCompile(`(?m)^[^{}/]*(?::has\([^{}]*\[hidden\]|\[hidden\]\)?[^,{}]*[+~])[^{}]*`)
	for _, path := range files {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if found := slow.Find(b); found != nil {
			t.Errorf("%s: %s", path, found)
		}
	}
	for text, want := range map[string]bool{
		".a:has(#b:not([hidden])) .c { }": true, ".a[hidden] + .b { }": true, ".a[hidden] .c ~ .b { }": true, ".a, .c:not([hidden]) ~ .b { }": true,
		"[hidden] { }": false, ".a[hidden], .b + .c { }": false, ".a + .b[hidden] { }": false,
	} {
		if slow.MatchString(text) != want {
			t.Errorf("%q: %v", text, !want)
		}
	}
}

// Text that copies on a click has a copy icon and reacts to the pointer, so it
// does not read as plain text.
func TestCopyActionsStyledAsClickable(t *testing.T) {
	srv := newTestServer(t)
	rec := doRequest(srv, "GET", "/static/app.css", "127.0.0.1:55123", nil)
	if rec.Code != 200 {
		t.Fatalf("GET /static/app.css: status %d", rec.Code)
	}
	css := rec.Body.String()
	for _, want := range []string{
		".copyable::before",
		".copyable:hover::before",
		"border-radius: var(--radius-full)",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("expected app.css to contain %q (copy-action styling)", want)
		}
	}
}

func TestTokensServedAndComplete(t *testing.T) {
	srv := newTestServer(t)
	rec := doRequest(srv, "GET", "/static/tokens.css", "127.0.0.1:55123", nil)
	if rec.Code != 200 {
		t.Fatalf("GET /static/tokens.css: status %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Errorf("Content-Type = %q, want text/css", ct)
	}
	css := rec.Body.String()
	for _, want := range []string{"--canvas:#0F1116", "--canvas:#FAFAFC", "--branch-4:#8F7BF0", "prefers-color-scheme: light", `[data-theme="light"]`, `:root:not([data-theme="dark"])`, "/Geist-Variable.woff2", "/GeistMono-Variable.woff2"} {
		if !strings.Contains(css, want) {
			t.Errorf("tokens.css missing %q", want)
		}
	}
}

func TestFontsEmbedded(t *testing.T) {
	srv := newTestServer(t)
	for _, font := range []string{"Geist-Variable.woff2", "GeistMono-Variable.woff2"} {
		rec := doRequest(srv, "GET", "/static/fonts/"+font, "127.0.0.1:55123", nil)
		if rec.Code != 200 || !strings.HasPrefix(rec.Body.String(), "wOF2") {
			t.Errorf("%s: status %d, or it is not a woff2 file", font, rec.Code)
		}
	}
}

// themeTokens are the colours of a block of tokens.css, by name.
func themeTokens(t *testing.T, css, selector string) map[string]string {
	t.Helper()
	_, block, ok := strings.Cut(css, selector+" {")
	if !ok {
		t.Fatalf("tokens.css has no block %s", selector)
	}
	block, _, _ = strings.Cut(block, "}")
	out := map[string]string{}
	for _, m := range regexp.MustCompile(`--([a-z0-9-]+):([^;]+);`).FindAllStringSubmatch(block, -1) {
		out[m[1]] = m[2]
	}
	return out
}

// luminance is the relative luminance of #RRGGBB (WCAG 2).
func luminance(t *testing.T, hex string) float64 {
	t.Helper()
	var c [3]uint8
	if _, err := fmt.Sscanf(hex, "#%02x%02x%02x", &c[0], &c[1], &c[2]); err != nil {
		t.Fatalf("%q: %v", hex, err)
	}
	var l float64
	for i, w := range []float64{0.2126, 0.7152, 0.0722} {
		v := float64(c[i]) / 255
		if v <= 0.04045 {
			v /= 12.92
		} else {
			v = math.Pow((v+0.055)/1.055, 2.4)
		}
		l += w * v
	}
	return l
}

// Text reads on every surface in both themes (WCAG AA, 4.5), and the light theme
// is the same whether the system asks for it or a person does.
func TestThemesHaveContrast(t *testing.T) {
	srv := newTestServer(t)
	css := doRequest(srv, "GET", "/static/tokens.css", "127.0.0.1:55123", nil).Body.String()
	dark, light := themeTokens(t, css, `:root, [data-theme="dark"]`), themeTokens(t, css, `:root[data-theme="light"]`)
	if system := themeTokens(t, css, `:root:not([data-theme="dark"])`); !maps.Equal(light, system) {
		t.Error("the two light blocks of tokens.css differ")
	}
	for theme, tokens := range map[string]map[string]string{"dark": dark, "light": light} {
		for _, text := range []string{"fg", "fg-muted", "fg-subtle", "accent-text", "ok", "attention", "failed", "busy", "off"} {
			for _, surface := range []string{"canvas", "chrome", "raised", "overlay", "selected", "tile", "well"} {
				a, b := luminance(t, tokens[text]), luminance(t, tokens[surface])
				if ratio := (max(a, b) + 0.05) / (min(a, b) + 0.05); ratio < 4.5 {
					t.Errorf("%s: %s on %s is %.2f", theme, text, surface, ratio)
				}
			}
		}
	}
}

// All colour lives in tokens.css; app.css only references variables.
func TestAppCSSHasNoHardCodedColours(t *testing.T) {
	srv := newTestServer(t)
	rec := doRequest(srv, "GET", "/static/app.css", "127.0.0.1:55123", nil)
	css := rec.Body.String()
	if m := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`).FindAllString(css, -1); len(m) > 0 {
		t.Errorf("app.css has hard-coded colours: %v", m)
	}
	if m := regexp.MustCompile(`rgba?\(`).FindAllString(css, -1); len(m) > 0 {
		t.Errorf("app.css has rgb()/rgba() colours: %d", len(m))
	}
}

func TestThemeToggleWired(t *testing.T) {
	srv := newTestServer(t)
	html := doRequest(srv, "GET", "/", "127.0.0.1:55123", nil).Body.String()
	for _, want := range []string{`/static/tokens.css`, `id="theme-toggle"`} {
		if !strings.Contains(html, want) {
			t.Errorf("index missing %q", want)
		}
	}
	if strings.Index(html, "tokens.css") > strings.Index(html, "app.css") {
		t.Error("tokens.css must load before app.css")
	}
	js := doRequest(srv, "GET", "/static/app.js", "127.0.0.1:55123", nil).Body.String()
	if !strings.Contains(js, "function setTheme(") {
		t.Error("app.js missing setTheme")
	}
}

// The page loads each script of static/ once. One that it forgets breaks a button and
// nothing says so.
func TestTheIndexLoadsEveryScript(t *testing.T) {
	html := doRequest(newTestServer(t), "GET", "/", "127.0.0.1:55123", nil).Body.String()
	var loads, files []string
	for _, m := range regexp.MustCompile(`<script src="/static/([^"]+)"></script>`).FindAllStringSubmatch(html, -1) {
		loads = append(loads, m[1])
	}
	paths, _ := filepath.Glob("static/*.js")
	for _, p := range paths {
		files = append(files, filepath.Base(p))
	}
	slices.Sort(loads)
	if len(files) == 0 || !slices.Equal(loads, files) {
		t.Errorf("the page loads %v, static/ has %v", loads, files)
	}
}

func TestThemeInitIsExternalScript(t *testing.T) {
	srv := newTestServer(t)
	html := doRequest(srv, "GET", "/", "127.0.0.1:55123", nil).Body.String()
	if !strings.Contains(html, `src="/static/theme-init.js"`) {
		t.Error("index must load /static/theme-init.js")
	}
	if strings.Index(html, "theme-init.js") > strings.Index(html, "tokens.css") {
		t.Error("theme-init.js must load before the stylesheets")
	}
	if regexp.MustCompile(`<script(\s[^>]*)?>`).FindAllString(html, -1) == nil {
		t.Fatal("no scripts found")
	}
	for _, m := range regexp.MustCompile(`<script[^>]*>`).FindAllString(html, -1) {
		if !strings.Contains(m, "src=") {
			t.Errorf("inline script blocked by CSP: %s", m)
		}
	}
	if rec := doRequest(srv, "GET", "/static/theme-init.js", "127.0.0.1:55123", nil); rec.Code != 200 {
		t.Errorf("theme-init.js status %d", rec.Code)
	}
}

// A person without a folder lands on Settings, whatever view is open.
func TestNoFolderYetOpensSettings(t *testing.T) {
	srv := newTestServer(t)
	js := doRequest(srv, "GET", "/static/app.js", "127.0.0.1:55123", nil).Body.String()
	if !strings.Contains(js, "autoShownSettings = true;\n          setView(\"settings\");") {
		t.Error("loadRepos must show Settings once, whatever view is open")
	}
}

// A success waits for its turn, a failure interrupts.
func TestToastRegions(t *testing.T) {
	srv := newTestServer(t)
	page := doRequest(srv, "GET", "/", "127.0.0.1:55123", nil).Body.String()
	for _, want := range []string{`id="toast-status" role="status" aria-live="polite"`, `id="toast-alert" role="alert"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page missing %s", want)
		}
	}
}
