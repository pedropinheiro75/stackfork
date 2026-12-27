package dashboard_test

import (
	"strings"
	"testing"
)

func section(t *testing.T, body, open, close string) string {
	t.Helper()
	i := strings.Index(body, open)
	if i < 0 {
		t.Fatalf("%s missing", open)
	}
	j := strings.Index(body[i:], close)
	if j < 0 {
		t.Fatalf("%s not closed", open)
	}
	return body[i : i+j]
}

// The page has a place for each part of Disk, and says what each table is about.
func TestDiskHasPlacesForItsParts(t *testing.T) {
	body := doRequest(newTestServer(t), "GET", "/", "127.0.0.1:55123", nil).Body.String()
	view := section(t, body, `<main id="view-disk"`, "</main>")
	for _, id := range []string{"disk-bar", "disk-kinds", "disk-scopes"} {
		if !strings.Contains(view, `<div id="`+id+`"></div>`) {
			t.Errorf("no place for %s:\n%s", id, view)
		}
	}
	head := section(t, body, `<div class="page-tools" data-for="disk" hidden>`, "\n")
	if !strings.Contains(head, `<div id="disk-used"></div>`) || !strings.Contains(head, `<div id="disk-do"></div>`) {
		t.Error(head)
	}
	for _, says := range []string{`<h2 id="disk-kinds-h">What takes space</h2>`, `<h2 id="disk-scopes-h">Environments you can remove</h2>`, "asks before anything does"} {
		if !strings.Contains(view, says) {
			t.Errorf("%q is missing:\n%s", says, view)
		}
	}
}

// The fields of Settings are on the page all the time, each with a place for what the server
// says about it, and Add folder is the one filled button.
func TestSettingsHasOneFilledButton(t *testing.T) {
	view := section(t, doRequest(newTestServer(t), "GET", "/", "127.0.0.1:55123", nil).Body.String(), `<main id="view-settings"`, "</main>")
	if strings.Count(view, "btn-primary") != 1 || !strings.Contains(view, `data-key="settings/folders/add">Add folder</button>`) {
		t.Errorf("Add folder is the one filled button:\n%s", view)
	}
	for _, part := range []string{"folders", "skip", "depth", "resume", "address", "secrets"} {
		if strings.Count(view, `<div id="settings-`+part+`"`) != 1 {
			t.Errorf("no place for %s:\n%s", part, view)
		}
	}
	if rows, says := strings.Count(view, `<section class="set"`), strings.Count(view, `<p class="form-error" role="alert"></p>`); rows != 6 || says != 4 {
		t.Errorf("%d rows, %d places for a refusal", rows, says)
	}
}

func TestLearnModalMarkup(t *testing.T) {
	srv := newTestServer(t)
	body := doRequest(srv, "GET", "/", "127.0.0.1:55123", nil).Body.String()
	m := section(t, body, `<dialog id="learn-modal"`, "</dialog>")
	for _, want := range []string{`aria-labelledby="learn-title"`, `id="learn-close"`, `id="learn-start"`, `btn-primary`, `id="learn-agents"`, `id="learn-copy"`} {
		if !strings.Contains(m, want) {
			t.Errorf("modal lacks %s:\n%s", want, m)
		}
	}
	if strings.Contains(m, "repo-btn") {
		t.Error("legacy repo-btn in modal")
	}
}

func TestPanelsCSS(t *testing.T) {
	srv := newTestServer(t)
	css := doRequest(srv, "GET", "/static/app.css", "127.0.0.1:55123", nil).Body.String()
	for _, want := range []string{"var(--shadow-modal)", "var(--surface-3)", "var(--radius-lg)", "prefers-reduced-motion"} {
		if !strings.Contains(css, want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
	if strings.Contains(css, "transition: all") {
		t.Error("transition: all")
	}
}
